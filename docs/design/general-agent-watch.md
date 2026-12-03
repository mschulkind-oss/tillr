---
title: "Any agent can wait on structured conditions and wake on deduplicated episodes without tillr"
status: in-review
stage: DESIGN
updated: 2026-12-03
tags: [watch, alerting, agents, tillr, contracts, design]
summary: "Separate the watch engine from the tillr store along two seams, an observation-source interface and a standalone watch state file, so any agent can watch files, logs, Git refs or processes and wake on deduplicated episodes, while existing tillr rules keep their meaning as one source adapter. Slices 1 through 7 (ObservationSource, standalone --state SQLite backend, jsonl/log/git/process sources, ad-hoc add/list/drop watches, provider-pinned event contract manifests, and 0..5 exit-code alignment) are built on HEAD; companion build plan general-agent-watch-plan.md holds only Slices 8 to 10 (s8 to s10) on OQ-GW1 to OQ-GW3."
next: "At lower priority than the drain's own work, rule OQ-GW1, OQ-GW2 and OQ-GW3 to unblock the remaining three slices (Tasks s8 to s10 in general-agent-watch-plan.md); Slices 1 through 7 are built on HEAD."
depends-on:
  - tillr-watch.md
  - tillr-utility-contracts.md
  - tillr-utility-contracts/tillr-watch.md
vantage:
  status-chip: true
---

# Any agent can wait on structured conditions and wake on deduplicated episodes without tillr

**Status:** 2026-12-03, verified on `HEAD` (`a966775d`). **Slices 1 through 7 are built:** Slice 1 (`bdece543`: `ObservationSource`, `memoryState`, `prepareSourceRule`, `TillrStoreSource`, store-free `git_refs`, and `TestSourceNeutralCoreFilesHaveZeroTillrImports` in [`tools/tillr/watch/`](../../tools/tillr/watch)); Slice 2 (`98459053`: standalone `--state` SQLite WAL backend in [`state_sqlite.go`](../../tools/tillr/watch/state_sqlite.go) and [`state_eval.go`](../../tools/tillr/watch/state_eval.go), optional `scope` / `[rule.source]` / `[rule.delivery]`, multi-owner delivery, and `--state` across runtime faces in [`tools/tillr-watch/state_cli.go`](../../tools/tillr-watch/state_cli.go)); Slice 3 (`8cb9665e`: `jsonl` and `log` sources in [`file_source.go`](../../tools/tillr/watch/file_source.go) with rotation/truncation and partial-line handling); Slice 4 (`067bb2ce`: standalone `git` and `process` sources plus `process` projection in [`git_source.go`](../../tools/tillr/watch/git_source.go) and [`process_source.go`](../../tools/tillr/watch/process_source.go)); Slice 5 (`f4dc6cb2`: ad-hoc `add`/`list`/`drop` watches in [`agent_watch.go`](../../tools/tillr/watch/agent_watch.go) and [`agent_watch_cli.go`](../../tools/tillr-watch/agent_watch_cli.go), `--once` retirement on `seen`, and standalone `lint --rules`); Slice 6 (`d80d59f4`: embedded event contract manifest in [`tools/tillr/eventcontract/`](../../tools/tillr/eventcontract) pinned by provider tests, deleting the `tillr-drain/drain` blank import from [`tools/tillr-watch/main.go`](../../tools/tillr-watch/main.go) and [`tools/tillr-watch/go.mod`](../../tools/tillr-watch/go.mod)); and Slice 7 (`94ca672e`: `0..5` exit-code alignment in [`tools/tillr-watch/exitcodes.go`](../../tools/tillr-watch/exitcodes.go), `SKILL.md` and contract sync, and cross-harness wakeup recipes in [`tools/tillr-watch/README.md`](../../tools/tillr-watch/README.md)). **Slices 8 to 10 are not built and wait on owner rulings:** `ls -d tools/agent-watch yolo-packs/agent-watch yolo-packs/tillr-watch` finds none (`s8`, [OQ-GW1](#OQ-GW1)); `state_cli.go` still refuses `[rule.source] type = "command"` as having no adapter in `--state` mode (`s9`, [OQ-GW2](#OQ-GW2)); and `rg -n 'watch\.db' tools/tillr/watch tools/tillr-watch tools/tillr-drain tools/tillr-view --glob '!*_test.go'` matches only [`tools/tillr-watch/README.md`](../../tools/tillr-watch/README.md) examples (`s10`, [OQ-GW3](#OQ-GW3)). Audited under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents): all three remaining OQs stay open because [OQ-GW1](#OQ-GW1) is a product/packaging call, [OQ-GW2](#OQ-GW2) is an execution-boundary policy call, and [OQ-GW3](#OQ-GW3) Option A revisits owner ruling [OQ-TW5](./tillr-watch.md#OQ-TW5). Companion build plan [`general-agent-watch-plan.md`](./general-agent-watch-plan.md) records Tasks `s2`–`s7` as built and holds Tasks `s8`, `s9`, and `s10` on [OQ-GW1](#OQ-GW1), [OQ-GW2](#OQ-GW2), and [OQ-GW3](#OQ-GW3). Only rows `R-GW1` to `R-GW4` in [§1](#1-requirements) and the [Decision Ledger](#decision-ledger) quote owner rulings; `D-GW1` to `D-GW12` and all companion-plan task cuts are the designer's decisions, and the owner may overturn any of them.

> **In short.** Separate the watch engine from the tillr store along two seams: an **observation
> source** interface for reading inputs and a standalone **watch state file** for episodes,
> cursors and ad-hoc watches. Any agent in any workspace can then watch files, logs, Git refs or
> processes without the rest of `tillr`, and the tillr store becomes one source adapter whose
> existing rules do not change meaning.

**Why it matters.** An agent outside `tillr` polls logs, build output, background servers and Git
refs by hand, or forgets what it was waiting on when its context is compacted. `tillr-watch`
refuses to start without a tillr store and links the drain at compile time
([§2](#2-what-is-already-general-and-what-is-tied-to-the-tillr-store)).

**The shape.** One Go watch engine with no `tillr` imports, fed by pluggable sources, persisting
episodes and per-owner cursors in its own SQLite file, and waking any harness through an ordinary
foreground `wait` process with explicit `seen` confirmation.

**Cost.** Two new abstractions (the source interface and the standalone state store) and a
contract-pinned `tillr` adapter.

**Start at** [§2](#2-what-is-already-general-and-what-is-tied-to-the-tillr-store), then
[§4](#4-what-a-rule-or-watch-may-observe-without-a-tillr-store) to
[§7](#7-how-an-agent-in-any-harness-is-woken).

**Needs your ruling:** [OQ-GW1](#OQ-GW1), [OQ-GW2](#OQ-GW2), [OQ-GW3](#OQ-GW3).

**Reads with:** [the tillr-watch design](./tillr-watch.md) (the episode state machine, the
temporal patterns and the foreground `wait` this generalizes),
[the alert workflow](../reference/tillr-watch-alert-workflow.md) (condition clearing vs accountable
settlement, silences, and external `--item` links in `--state` mode),
[every tillr utility has a written contract](./tillr-utility-contracts.md) and
[the tillr-watch contract](./tillr-utility-contracts/tillr-watch.md) (how the general tool and
`tillr` depend on each other),
[the companion build plan](./general-agent-watch-plan.md) (Tasks `s2` to `s10` and per-step
question holds), and [the momentum principle](./momentum-principle.md).

**Words.** **Episode**, **subject key**, **clearing event** and **notice batch** keep their
meanings from [the tillr-watch design](./tillr-watch.md). **Contract** and **reach-in** keep
theirs from [the utility contracts design](./tillr-utility-contracts.md). Four terms are coined
here:

- **Observation source**: a named read-only input adapter that yields timestamped, numbered
  records to the watch engine. Not an action runner; it never changes what it reads.
- **Observation**: one normalized record `(seq, ts, kind, fields)` from a source, evaluated by the
  same pattern and expression machinery wherever it came from.
- **Watch state file**: the watcher's own SQLite database (`--state <path>`) holding episodes,
  notice events, per-owner cursors, rule overrides and ad-hoc watches. Not a tillr store; it
  carries no items, runs or lanes.
- **Ad-hoc watch**: a rule registered from the command line into the watch state file for a
  condition one agent is waiting on now, evaluated by the same engine as a rule file.

---

## 1. Requirements

The owner said on 2026-11-21 (`R-GW1`), verbatim:

> "I want, you can file this as a lower priority, but I want this tiller watch command to be usable by any agent for any purpose that it wants, with or without the rest of tiller. This seems like such a useful thing to have some alerting system for agents. Let's generalize it somehow."

("tiller" is speech-to-text for `tillr`.) Three requirements follow from those words:

1. **Lower priority than the drain's own work** (*designer's roadmap placement `D-GW11`, which the owner may overturn*, puts this entry behind active drain work on [the tillr roadmap](../tillr/roadmap.md)).
2. **Usable by any agent for any purpose, with or without `tillr`.** Starting, evaluating and
   waiting need no tillr store, no drain binary or package, and no charter or workflow
   configuration.
3. **One alerting system, generalized, not forked.** The tillr rules stay on the same engine and
   keep their meaning.

Three standing owner rulings also bind the design, quoted from their dated records:

- **No automatic remedy (`R-GW2`, [OQ-TW2](./tillr-watch.md#OQ-TW2), 2026-11-21):** *"Every single one of these sounds like a fallback to cover an issue. We don't cover issues. We use this to find the issues and fix them."*
- **No silent fallbacks (`R-GW3`, [`D-JL24`](../reference/tillr-judge-and-lifecycle.md#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27), 2026-11-20):** *"I hate fallbacks... We need deliberate choices, not fallbacks."*
- **Written utility contracts pinned by fast unit tests (`R-GW4`, [utility contracts](./tillr-utility-contracts.md#1-the-ruling), 2026-11-21):** *"So not just Vue should have a contract, all of the Tiller utilities should have a contract. They are separate utilities, so they need to have a defined API and what they expect from others."*

An alert informs an agent; it never fails, benches or caps work ([D-TW2](./tillr-watch.md#D-TW2)).
Everything not settled by those owner words is either left open in [OQ-GW1](#OQ-GW1)–[OQ-GW3](#OQ-GW3)
or chosen as a designer decision (`D-GW1`–`D-GW12`) that the owner may overturn.

---

## 2. What is already general and what is tied to the tillr store

### 2.1 What is already domain-general on `HEAD`

- **The source-neutral evaluation core and standalone backend (`bdece543`, `98459053`, `8cb9665e`, `067bb2ce`, `f4dc6cb2`)** in [`tools/tillr/watch/`](../../tools/tillr/watch):
  `source.go`, `pattern.go`, `git.go`, `projection.go`, `bundle.go`, `expression.go`,
  `rule_source.go`, `state.go`, `state_sqlite.go`, `state_eval.go`, `file_source.go`,
  `git_source.go` and `process_source.go` (plus `agent_watch.go`) carry zero `tillr/*` imports
  (enforced by `TestSourceNeutralCoreFilesHaveZeroTillrImports` in
  [`source_eval_test.go`](../../tools/tillr/watch/source_eval_test.go)).
- **The temporal pattern evaluators** (`pattern.go`, `source.go`, `eval.go`), with
  window filtering, repeat collapsing, clearing events, subject extraction and one open episode
  per rule and subject ([D-TW5](./tillr-watch.md#D-TW5)). They operate on `Observation` records
  with scalar fields and know nothing of items, lanes or runs.
- **The expression language** (`expression.go`): total, deterministic and not Turing-complete.
- **The bounded notice bundle** (`bundle.go`): structured guidance and recent events, truncated
  deterministically to 8 KiB.
- **The four passive non-`tillr` observation sources** (`file_source.go`, `git_source.go`,
  `process_source.go`, `git.go`): `jsonl`, `log`, `git` (`GIT_OPTIONAL_LOCKS=0`), and `process`
  (with kernel start-time PID-reuse detection and the `process` projection).
- **Standalone `--state` SQLite persistence, ad-hoc watches, and CLI delivery**
  (`state_sqlite.go`, `state_eval.go`, `agent_watch.go`, and `tools/tillr-watch`: `state_cli.go`,
  `agent_watch_cli.go`, `attachment.go`, `wake.go`, `wait.go`, `exitcodes.go`): POSIX read locks
  the kernel releases on kill, `fsnotify` directory watches with a fallback ticker, `0..5` exit
  codes, and zero Go module dependencies on `tillr-drain` or other `tillr-*` utilities
  ([`tools/tillr-watch/go.mod`](../../tools/tillr-watch/go.mod)).

### 2.2 The five couplings, what landed, and what still separates

Splitting `tillr-watch` along these five seams rather than building a second watcher is the
designer's decision `D-GW1` *(the owner may overturn it)*:

| # | Coupling | State on `HEAD` (`a966775d`) | What remains |
| :--- | :--- | :--- | :--- |
| **C1** | **Compile-time event registry.** `main.go` blank-imported `tillr-drain/drain` (`RI-42`) and gate kinds (`gate.*`) could not be linked via Go import. | **Separated in Slice 6 (`d80d59f4`):** blank import deleted from `tools/tillr-watch/main.go` and `go.mod`; embedded event contract manifest in [`tools/tillr/eventcontract/`](../../tools/tillr/eventcontract) pinned by provider tests; `gate.*` events watchable. | None. |
| **C2** | **SQL over the store's `events` table.** | **Separated in Slices 1, 3, and 4 (`bdece543`, `8cb9665e`, `067bb2ce`):** `ObservationSource` (`source.go`), `TillrStoreSource` (`tillr_source.go`), and passive `jsonl`, `log`, `git`, and `process` adapters all built. | Optional `command` probe source awaits [OQ-GW2](#OQ-GW2) (`s9`). |
| **C3** | **Store scopes and projections.** `validateRule` (`rules.go`) previously required store `scope` and limited `reads.projections`. | **Separated in Slices 1, 2, and 4 (`bdece543`, `98459053`, `067bb2ce`):** `scope` defaults to `"*"`, `[rule.source]` / `[source.<alias>]` implemented, and `process` projection registered. | None. |
| **C4** | **Episodes, overrides, settlements and delivery cursors inside `.tillr/state.db`.** | **Separated for `--state` in Slices 2 and 5 (`98459053`, `f4dc6cb2`):** standalone `--state` SQLite WAL file owns episodes, settlements, silences, external item links, per-owner cursors, overrides, and `agent_watches`, delivering to `"*"` and any matching `<role>` receiver. | Whether `--store` mode moves watch tables to sidecar `.tillr/watch.db` awaits [OQ-GW3](#OQ-GW3) (`s10`). |
| **C5** | **CLI, exit codes and packaging.** | **Separated for `--state` and exit codes in Slices 2 and 7 (`98459053`, `94ca672e`):** `--state` runs with no `--store`; exit codes aligned to `0..5` (`1` on quiet timeout); `SKILL.md`, contract, and [`tools/tillr-watch/README.md`](../../tools/tillr-watch/README.md) updated. | Standalone command name and pack await [OQ-GW1](#OQ-GW1) (`s8`). |

---

## 3. Principles and standing boundaries

1. **Observe and inform; never act** ([OQ-TW2](./tillr-watch.md#OQ-TW2)). Firing writes watch
   state and wakes receivers. No rule declares a remedy, runs a command in response, signals a
   process or edits a file. Guidance is plain text for the woken agent
   ([D-TW42](./tillr-watch.md#D-TW42)).
2. **Never fail, bench or cap work** ([D-TW2](./tillr-watch.md#D-TW2)). Counts and windows exist
   only to fold a noisy signal into one episode.
3. **No silent fallbacks.** A missing path, a malformed line, an unresolved ref or an unknown
   schema is reported as exactly that.
4. **Total, side-effect-free evaluation** ([D-TW4](./tillr-watch.md#D-TW4)). Every pass reads a
   bounded window and finishes in predictable time.
5. **One episode per rule and subject** ([D-TW5](./tillr-watch.md#D-TW5)). A condition that stays
   true wakes a receiver once.
6. **Printing is not confirmation** ([D-TW11](./tillr-watch.md#D-TW11),
   [D-TW14](./tillr-watch.md#D-TW14)). A notice stays pending until the agent confirms it.
7. **Harness neutrality.** Waking uses process exit and standard output, never a harness plugin
   ([OQ-TW3](./tillr-watch.md#OQ-TW3)).
8. **No `tillr` reach-ins.** The engine imports nothing from `tillr`; the adapter reads only
   declared contract surfaces.

---

## 4. What a rule or watch may observe without a tillr store

### 4.1 The observation record and source contract

Normalizing every input into `Observation` records through `ObservationSource` (`ReadWindow`,
`Project`, `WatchTargets`, built in [`tools/tillr/watch/source.go`](../../tools/tillr/watch/source.go)
in `bdece543`) is the designer's decision `D-GW2` *(the owner may overturn it)*:

| Field | Meaning |
| :--- | :--- |
| `seq` | Source-local increasing cursor within the source's current epoch (`SourceCursor{Epoch, Seq}`). |
| `ts` | Timestamp: the record's own when declared and valid, otherwise the time the watcher observed it. |
| `source` | Logical source name (`"jsonl"`, `"log"`, `"git"`, `"process"`, `"tillr"`, or a configured alias). |
| `kind` | Record kind. |
| `fields` | A JSON-compatible map read by predicates, grouping and templates. |

A source provides three read-only operations: read the observations in a time window (with a
`SkippedLines` count of malformed records skipped, reported and never dropped silently); answer
named projections; and name the filesystem paths to watch (`WatchTargets()`) plus any poll interval.

### 4.2 Non-tillr observation sources

Shipping four passive sources in core and gating `command` on [OQ-GW2](#OQ-GW2) is the designer's
decision `D-GW3` *(the owner may overturn it)*:

| Source | Observes | Wakes on |
| :--- | :--- | :--- |
| `jsonl` | An append-only file of JSON lines (`path`, optional `kind_field` defaulting to `"kind"` then `"record"`, optional `ts_field`, `max_scan_bytes` defaulting to `4 MiB`). | A watch on the parent directory, plus a fallback ticker. |
| `log` | An append-only text log (`path`, optional RE2 `match` pattern, `line_kind` defaulting to `"line"`, `max_scan_bytes` defaulting to `4 MiB`). Matching lines become observations whose named capture groups `(?P<name>...)` and raw `line` are fields. | The same. |
| `git` | A repository on disk (`repo`): `ref.updated` observations on ref movements, plus commit distance and age between two refs (`git_refs`, `lag_behind`). | Watches on `<gitdir>/refs`, `<gitdir>/HEAD` and `<gitdir>/packed-refs`, plus a fallback ticker. |
| `process` | A local process named by `pid`, `pid_file` or POSIX `fcntl` `lock_file`, with start-time identity so a reused pid is never mistaken for the original (`process.alive` / `process.exited`, `poll_every` default `2s`, minimum `500ms`). | A poll ticker (and lock/pid parent directory watch when file-backed). |
| `command` | Only if [OQ-GW2](#OQ-GW2) allows it (`s9`): a read-only argument vector (`argv` string array, no shell) run on an interval (`every >= 5s`, `timeout <= 30s`, `<= 256 KiB` output cap). Never run in response to an alert. | A poll ticker. |

### 4.3 Projections without a tillr store

`git_refs` (already store-free in `git.go`) and `process` (`process.alive`, `process.pid`) belong
to the core (`D-GW3`). `items`, `charter`, `workflow_selections` and `fixer_checks` belong to
`TillrStoreSource`; a rule that asks for one with no tillr source is reported as not evaluated,
with the reason (`prepareSourceRule` in `source.go`).

### 4.4 Missing, unreadable, rotated, or truncated sources

Explicitly handling and reporting each messy-workspace edge case is the designer's decision
`D-GW4` *(the owner may overturn it)*:

1. **The file does not exist yet.** The source reports `"source not ready: missing <path>"`,
   watches the parent directory, and reads from byte zero when the file appears. A rule waiting
   for silence (`duration_without_event`) still measures from when the watcher attached.
2. **Rotation or truncation.** `source_cursors` records `(dev, ino, byte_offset, epoch)`. A
   changed `(dev, ino)` or a file size below `byte_offset` increments `epoch`, restarts at offset
   zero, and reports the rotation once.
3. **Malformed or partial lines.** A trailing line with no newline is held until the writer
   finishes it (`byte_offset` stays at the start of the incomplete line). A complete line that
   fails to parse increments `SkippedLines` and is reported on stderr with file and line number.
4. **Pid reuse.** A pid whose recorded kernel start time (`/proc/<pid>/stat` on Linux,
   `ps -o lstart=` fallback elsewhere) has changed is recorded as `process.exited`.

---

## 5. How rules and one-command agent watches are written

Both forms compile to the same `Rule` struct in [`tools/tillr/watch/rules.go`](../../tools/tillr/watch/rules.go)
and run through the same episode machine.

### 5.1 Standing rule files

A rule file uses the exact `[[rule]]` TOML schema of [`tools/tillr-watch/rules/*.toml`](../../tools/tillr-watch/rules)
with three backwards-compatible generalizations *(designer's decision `D-GW5`; the owner may
overturn it)*: `scope` is optional (defaulting to `"*"`), `[rule.delivery]` accepts `"*"` or any
explicit `<role>` handle in `receiver` alongside `"foreground"`, `"subscribers"`, `"triage"`, and
`"operator-session"` (with binary `remediation = "auto-item" | "escalate"` required since
`f8a45056`, and `EffectiveReceiver()` preserving explicit `"*"`, `"subscribers"`, or custom
`<role>` handles), and `[rule.source]` (or `[rule.source] name = "<alias>"` referencing a shared
`[source.<alias>]` table) names the rule's source. Relative paths resolve against `--root`.

```toml
# Alert once per package when it fails 3 times in 15 minutes, and clear when it passes.
[[rule]]
id = "repeated-package-test-failure"
severity = "warning"

[rule.source]
type = "jsonl"
path = ".logs/test-events.jsonl"
kind_field = "event"

[rule.reads]
events = ["package.fail", "package.pass"]

[rule.when]
pattern = "count_in_window"
match = 'kind == "package.fail"'
group_by = "package"
threshold = 3
window = "15m"
clear_when = 'kind == "package.pass"'

[rule.guidance]
summary = "Package {subject} failed 3 times in 15m without a pass."

[rule.delivery]
remediation = "escalate"
receiver = "*"
```

### 5.2 One-command ad-hoc watches

An agent waiting for a log line, JSONL record, ref lag, or process exit registers a watch in one
command *(designer's decision `D-GW6`; the owner may overturn it)*, extending the agent watches of
[D-TW8](./tillr-watch.md#D-TW8) to work with no tillr store:

```sh
<watch-cmd> add --state tmp/watch.db --id api-ready --log tmp/api.log \
  --matches '(?P<state>Listening on :8080|FATAL: .*)' --once --owner agent-main \
  --severity warning --note "API startup finished or faulted; inspect the state field."
<watch-cmd> list --state tmp/watch.db
<watch-cmd> drop --state tmp/watch.db api-ready
```

(`--where` and `--clear-where` on `add` compile to `RuleWhen.Match` and `RuleWhen.ClearWhen`.)
Ad-hoc watches live in `agent_watches` inside the watch state file, so they survive compaction, a
`wait` timeout and a harness restart. A `--once` watch retires only when the receiver confirms the
notice via `seen --through <seq>` (or `wait --seen-through <seq>`), never on printing.

### 5.3 How existing tillr rules keep their meaning

The 56 embedded rule files in [`tools/tillr-watch/rules/`](../../tools/tillr-watch/rules) (loaded
via `shipped_rules.go`, `da8eedec`) name no `[rule.source]`. With `--store`, a rule that names no
source reads `TillrStoreSource` at that path, so every shipped rule and repository `[[override]]`
loads unchanged (`D-GW5`). Without `--store` (`--state` mode), shipped `tillr` rules are not
loaded by default and a rule file that omits `[rule.source]` is refused at load time with a
message naming the missing `[rule.source]` table. Nothing is guessed.

---

## 6. Where episodes, cursors, and overrides live

With no tillr store, state lives in one self-initializing SQLite WAL file named by `--state`
*(designer's decision `D-GW7`; the owner may overturn it)*:

- **An explicit path, never a hidden global file.** Every stateful command requires `--state`
  or `--store`; only `lint` is stateless. Nothing is shared across workspaces unless two
  commands name the same file.
- **Write-ahead logging with read-before-write planning.** Evaluation runs on a read snapshot and
  applies its changes in one short write transaction, so `status` opens `--state` read-only (and
  creates no file if `--state` does not exist yet) and concurrent waiters do not starve each other.
- **What the file holds:** `watch_meta` (schema version); `source_cursors` (per-source cursors
  with `(dev, ino, byte_offset, epoch, seq)`); `alert_episodes` (carrying both condition state and
  accountable settlement outcomes `investigate` / `settle` per
  [the alert workflow](../reference/tillr-watch-alert-workflow.md) `D-AW10`); `watch_events` (notice events
  with one increasing sequence across all sources, which delivery cursors index);
  `delivery_cursors` (one `(shown_seq, seen_seq)` cursor per owner handle);
  `watch_rule_baselines`; `watch_rule_overrides`; `watch_silences`; `alert_item_links` (accepting
  any non-empty external ticket/issue reference under `--item` when no `tillr` store is open, per
  `D-AW10`); and `agent_watches` (`f4dc6cb2`).
- **Attachment locks** sit beside the file (`<state>.watch-attached/<sha256(owner)>.lock`), one
  per owner, so `status` tells a live waiter from a killed one.

Whether `--store` mode keeps these tables in `.tillr/state.db` or moves them to a sidecar
`.tillr/watch.db` is [OQ-GW3](#OQ-GW3) (Task `s10`).

---

## 7. How an agent in any harness is woken

Waking any harness through an ordinary `wait` process, bounded JSON notice bundles, a `re-arm:`
line, and explicit `seen` confirmation is the designer's decision `D-GW8` *(the owner may overturn
it)*:

### 7.1 The harness-neutral wait contract

1. **One command evaluates, waits and prints.** `wait` records an optional `--seen-through <N>`
   confirmation of the previous batch, takes the attachment lock, evaluates once, and either
   returns at once with pending notices (`exit 0`) or sleeps on `WatchTargets()` (`fsnotify` plus
   source poll intervals) until an episode opens (`exit 0`) or `--timeout` passes (`exit 1`,
   `94ca672e`). `wait --follow` stays alive for harnesses with persistent output watches, emitting
   a new batch only when an episode opens above `shown_seq` or after `seen` advances.
2. **A self-contained notice batch.** One header line (`WATCH_NOTICE <n> pending, through_seq <seq>`
   in `--state` mode; `TILLR_WATCH_NOTICE <n> pending, through_seq <seq>` preserved in `--store`
   mode) carrying the batch's last sequence, one JSON line per notice holding the bounded `<= 8 KiB`
   bundle, and one `re-arm:` line with the exact command to run next.
3. **Explicit confirmation.** Printing advances `shown_seq`. Only the `re-arm:` command
   (`--seen-through <N>`) or `seen --through <N>` advances `seen_seq`.

### 7.2 Delivery in Pi, Claude Code, and other harnesses

| Harness | Attaches by | Wakes by |
| :--- | :--- | :--- |
| Pi | A background task running `wait --follow` with an output watch on the notice header, or a one-shot `wait` whose exit wakes the session. | The output watch firing, or the task exiting. |
| Claude Code | A background shell call running `wait` with a timeout inside the harness ceiling. | The call exiting with the batch on standard output. |
| Any other shell | A background job where available, or a foreground `wait`. | The command returning. |

In each, the agent confirms and continues by running the printed `re-arm:` line.

### 7.3 Crashes, compactions, and multiple watchers

| Event | Outcome |
| :--- | :--- |
| Context compaction | The `wait` child stays alive and `status` reports it attached, so the agent reuses it. Cursors and episodes are in SQLite, not in model context. |
| Watcher killed | The kernel drops the lock. The next `wait` for that owner reprints every notice above the seen cursor. |
| Two agents, two roles | Each owner handle has its own cursor and lock; one confirming does not confirm for the other. |
| Two waiters, one owner | The second reports that a watcher is already attached; cursor updates stay serialized. |

---

## 8. How the general watcher and tillr depend on each other

```text
  general watch engine      (no imports from tillr; core files enforced in bdece543)
        ▲             ▲
        │             │
  standalone CLI   TillrStoreSource (tools/tillr/watch/tillr_source.go; reads contracted surfaces only)
```

These module and CLI boundaries are the designer's decisions `D-GW9` and `D-GW10` *(the owner may
overturn them)*:

1. **The engine imports nothing from `tillr` (`D-GW9`, core files enforced since `bdece543`).** A
   change to any tillr utility cannot fail its build.
2. **The blank import is gone, and gate events are watchable (`D-GW9`, built in `d80d59f4`).**
   Each utility (`tillr`, `tillr-item`, `tillr-run`, `tillr-land`, `tillr-drain`, `tillr-gate`)
   pins its emitted event kinds in a fast unit test in its own module against the embedded event
   contract manifest in [`tools/tillr/eventcontract/`](../../tools/tillr/eventcontract) (and
   [`shipped_kinds_test.go`](../../tools/tillr-watch/shipped_kinds_test.go) enforces zero
   `tillr-*` utility module dependencies). `TillrStoreSource` validates a rule's kinds against
   that manifest, `_ "github.com/mschulkind-oss/tillr-drain/drain"` has been deleted from
   [`tools/tillr-watch/main.go`](../../tools/tillr-watch/main.go), and `tillr-drain` has been
   dropped from [`tools/tillr-watch/go.mod`](../../tools/tillr-watch/go.mod). That clears
   `RI-42` and the event-kind half of `RI-46` in
   [the utility contracts design](./tillr-utility-contracts.md), and lets rules watch
   `gate.change`, `gate.plan`, `gate.shadow`, and `gate.verdict`.
3. **Store reads stay inside the table contract.** `TillrStoreSource` reads `.tillr/state.db`
   through `store.Reader` (`store.OpenRead` once [OQ-GW3](#OQ-GW3) Option A lands in `s10`).
4. **One exit-code table (`D-GW10`, built in `94ca672e`)** aligned with
   [`tools/tillr/record/exit.go`](../../tools/tillr/record/exit.go) in
   [`tools/tillr-watch/exitcodes.go`](../../tools/tillr-watch/exitcodes.go) for both `--state`
   and `--store`: `0` (`ExitOK`) success or notices delivered; `1` (`ExitNegative`) a negative
   answer (a quiet `wait --timeout`, `lint` errors); `2` (`ExitUsage`) usage or bad arguments;
   `3` (`ExitIncompatible`) incompatible schema or store failure stopping `wait`; `4`
   (`ExitExternal`) external I/O or Git failure; `5` (`ExitInternal`) internal error.
   [The operating skill](../../yolo-packs/tillr/skills/tillr-operating/SKILL.md),
   [the tillr-watch contract](./tillr-utility-contracts/tillr-watch.md), and
   [`tools/tillr-watch/README.md`](../../tools/tillr-watch/README.md) are synced with `94ca672e`.

---

## 9. The build, in slices that each land alone

Cutting the build into ten slices behind active drain work (`D-GW11`, `D-GW12`) and staging Slices
2 to 10 in [`general-agent-watch-plan.md`](./general-agent-watch-plan.md) are the designer's
decisions *(the owner may overturn them)*. Slices 1 through 7 are built on `HEAD`; only Slices 8,
9, and 10 (`s8`, `s9`, `s10`) remain, and each waits on [OQ-GW1](#OQ-GW1), [OQ-GW2](#OQ-GW2), or
[OQ-GW3](#OQ-GW3).

| Slice | Plan task | Builds | Done when | Follows | Waits on |
| :--- | :--- | :--- | :--- | :--- | :--- |
| 1 | **Built (`bdece543`)** | The source-neutral engine seam (`ObservationSource`, `memoryState`, `prepareSourceRule`) and `TillrStoreSource` (`source.go`, `tillr_source.go`, `git.go`). | `TestSourceNeutralCoreFilesHaveZeroTillrImports` and `TestInMemorySourceAllSixPatternsClearingSkipsGitRefsAndTruncation` pass with no store open. | — | — |
| 2 | **Built (`98459053`)** ([`s2`](./general-agent-watch-plan.md#task-s2-add-standalone---state-sqlite-backend-optional-rule-scope-and-rulesource-and-multi-owner-delivery)) | The standalone `--state` SQLite file, optional `scope` / `[rule.source]` / `[rule.delivery]`, `"*"` and `<role>` receivers, and `--state` across runtime faces. | `eval`, `status`, `wait`, `seen`, `ack`, `investigate`, `settle` and `silence` run with `--state` alone; two owners hold independent cursors. | Slice 1 (`bdece543`) | — |
| 3 | **Built (`8cb9665e`)** ([`s3`](./general-agent-watch-plan.md#task-s3-implement-jsonl-and-log-appended-file-observation-sources-with-rotation-and-partial-line-handling)) | The `jsonl` and `log` (RE2 capture) sources plus `WatchTargets()` filesystem wakeups. | Tests cover live append, a file created late, rotation/truncation (`epoch`), incomplete trailing lines, malformed-line skip counts and capture fields. | `s2` | — |
| 4 | **Built (`067bb2ce`)** ([`s4`](./general-agent-watch-plan.md#task-s4-implement-standalone-git-and-process-observation-sources-and-process-projection)) | The standalone `git` and `process` sources plus the `process` projection. | Tests cover branch lag with `--state` alone, process exit within `<= 2s`, pid reuse via start-time check and POSIX lockfile release. | `s2` | — |
| 5 | **Built (`f4dc6cb2`)** ([`s5`](./general-agent-watch-plan.md#task-s5-add-one-command-ad-hoc-watches-add-list-drop-and-standalone-lint)) | Ad-hoc watches (`add`, `list`, `drop`) in `agent_watches` and standalone `lint --rules`. | A `--once` watch survives an unconfirmed `wait` (`shown_seq > seen_seq`) and a restart, and retires only on `seen`. | `s3`, `s4` | — |
| 6 | **Built (`d80d59f4`)** ([`s6`](./general-agent-watch-plan.md#task-s6-replace-the-tillr-drain-blank-import-with-provider-pinned-event-contract-manifests)) | Provider-pinned event contract manifests in place of the `tillr-drain/drain` blank import. | `go list -deps` of `tools/tillr-watch` names no other `tillr-*` utility, and rules naming `gate.*` events load and evaluate. | Slice 1 (`bdece543`) | — |
| 7 | **Built (`94ca672e`)** ([`s7`](./general-agent-watch-plan.md#task-s7-align-exit-codes-to-05-update-skillmd-and-document-cross-harness-wakeup-recipes)) | Exit-code alignment (`0..5`, `1` on quiet timeout), `SKILL.md` / contract sync, and harness wakeup recipes (`--follow` and one-shot). | Conformance tests assert codes `0..5`, `tillrdocs` passes on `SKILL.md`, and `--follow` + one-shot wakeup tests pass. | `s2` | — |
| 8 | [`s8`](./general-agent-watch-plan.md#task-s8-package-the-standalone-watcher-command-and-yolo-pack) | Command name and yolo pack ([OQ-GW1](#OQ-GW1)). | A workspace with no `tools/` on `PATH` and no `tillr` store runs the watcher from its pack while `tillr watch --store` keeps working. | `s5`, `s7` | [OQ-GW1](#OQ-GW1) |
| 9 | [`s9`](./general-agent-watch-plan.md#task-s9-implement-or-retire-the-bounded-shell-less-command-probe-source) | The `command` source, if [OQ-GW2](#OQ-GW2) selects Option B (or cancelled on Option A). | Tests cover JSON/line output parsing, non-zero exit, `<= 30s` timeout, `<= 256 KiB` cap and static refusal of a shell. | `s2`, `s5` | [OQ-GW2](#OQ-GW2) |
| 10 | [`s10`](./general-agent-watch-plan.md#task-s10-migrate---store-watch-tables-to-sidecar-tillrwatchdb-or-retain-tillrstatedb) | Sidecar `.tillr/watch.db` episode storage in `--store` mode, if [OQ-GW3](#OQ-GW3) selects Option A (or cancelled on Option B). | `tillr watch` opens `.tillr/state.db` `SQLITE_OPEN_READONLY` and writes zero bytes to it while `tillr-drain` and `tillr-view` read `.tillr/watch.db`. | `s2`, `s6` | [OQ-GW3](#OQ-GW3) |

---

## 10. What this does not do

- It runs no remedy, hook or recovery script when an alert fires.
- It does not fail, stop or cap any run, task or queue item.
- It adds no harness extension or turn injector.
- It builds no network daemon or cross-machine broker; every source and state file is local.
- It changes the syntax or meaning of no existing rule.

---

## 11. Alternatives considered

| Alternative | Why not |
| :--- | :--- |
| A second watch tool built from scratch | Duplicates the pattern machines, clearing logic, expression evaluator, bundle, lock and delivery, against the requirement of one system. |
| Require every agent to initialize a tillr store | Forces the item, run and lane schema on projects that only want to watch a log. |
| A JSON state file | Concurrent `wait`, `seen` and `status` need snapshot reads and serialized cursor updates; SQLite is already linked. |
| A default state file in the home directory | Mixes episodes and cursors across unrelated workspaces. |
| Per-harness wake plugins | Ruled out in [OQ-TW3](./tillr-watch.md#OQ-TW3); an ordinary `wait` works everywhere. |
| More blank imports to register gate kinds | The gate is a `main` package and cannot be imported, and linking every utility into the watcher is a reach-in. |

---

## Open Questions

1. 💬 **OQ-GW1: What command name and pack should ship the general watcher?**

   An agent in a repository with no tillr store wants to watch a build log and wake when an error pattern appears. `tillr-watch` is reached as `tillr watch` and is built only inside `yolo-packs/tillr` ([D-TW24](./tillr-watch.md#D-TW24)); another workspace without `tillr` does not load it separately. Task `s8` in [`general-agent-watch-plan.md`](./general-agent-watch-plan.md) waits on this ruling; Slices 1 through 7 are already built on `HEAD`.

   - **A — Ship a standalone `agent-watch` binary and pack, with `tillr watch` delegating to it.** Any workspace gets `agent-watch` without installing `tillr`. Existing `tillr watch --store ...` calls keep working.

   - **B — Keep one binary name `tillr-watch` and ship it in a small pack.** Every skill and notice uses one name everywhere, even in workspaces that never touch the rest of `tillr`.

   <!-- vantage: question id=OQ-GW1 leaning="A (a standalone agent-watch binary and pack, with tillr watch delegating to it) — the requirement is use with or without the rest of tillr, and a standalone binary lets other workspaces include it cleanly while tillr watch stays an unbroken alias." -->

   _Leaning:_ A (a standalone `agent-watch` binary and pack, with `tillr watch` delegating to it) — the requirement is use with or without the rest of `tillr`, and a standalone binary lets other workspaces include it cleanly while `tillr watch` stays an unbroken alias.

   **Answer:**
   > _(empty — fill in when decided)_

2. 💬 **OQ-GW2: May a watch rule run a configured probe command on an interval, or read passive sources only?**

   An agent wants an alert when a remote pull-request check fails or a local HTTP endpoint stops answering. The passive sources read local files, Git refs and process state without starting anything. A `command` source lets a rule poll a read-only command directly. Running a user-supplied command crosses from reading into executing, so a careless probe could change state even though alerts run no remedy ([OQ-TW2](./tillr-watch.md#OQ-TW2)). (Inside `tillr`, hosted GitHub Actions CI already chose `tillr-drain` observation in [`tillr-hosted-ci-watch.md`](./tillr-hosted-ci-watch.md) and read-face timing chose an in-loop sampler in [`tillr-read-face-timing.md`](./tillr-read-face-timing.md), so neither waits on this question.) Task `s9` in [`general-agent-watch-plan.md`](./general-agent-watch-plan.md) waits on this ruling; Slices 1 through 7 are already built on `HEAD`.

   - **A — Passive sources only.** The watcher never executes a user command. To watch an external check, the agent starts its own loop that appends JSON lines to a file and watches that file.

   - **B — Allow a `command` source with a shell-less argument vector, a minimum interval and bounded output.** A rule polls a command directly (`argv` array, no shell, `every >= 5s`, `timeout <= 30s`, `<= 256 KiB` cap). Probes run only to read input, never in response to an alert.

   <!-- vantage: question id=OQ-GW2 leaning="B (a command source with a shell-less argument vector, a minimum interval and bounded output) — watching CI checks, ports or external tools is one of the commonest reasons an agent polls in a loop, and forbidding a shell and post-alert commands keeps OQ-TW2 intact." -->

   _Leaning:_ B (a `command` source with a shell-less argument vector, a minimum interval and bounded output) — watching CI checks, ports or external tools is one of the commonest reasons an agent polls in a loop, and forbidding a shell and post-alert commands keeps [OQ-TW2](./tillr-watch.md#OQ-TW2) intact.

   **Answer:**
   > _(empty — fill in when decided)_

3. 💬 **OQ-GW3: When watching a tillr store, should alert episodes and rule overrides move to a sidecar watch file or stay inside the store?**

   With no tillr store, the watcher keeps its state in its own `--state` file. With `--store`, `tillr-watch` currently writes `alert_episodes`, `watch_events`, `foreground_delivery`, `watch_rule_baselines`, `watch_rule_overrides`, `watch_silences`, and `alert_item_links` into `.tillr/state.db`, where [OQ-TW5](./tillr-watch.md#OQ-TW5) placed live overrides. Once the store is one input source among others, a sidecar `.tillr/watch.db` makes `.tillr/state.db` read-only to the watcher. Task `s10` in [`general-agent-watch-plan.md`](./general-agent-watch-plan.md) waits on this ruling; Slices 1 through 7 are already built on `HEAD`.

   - **A — A sidecar watch file beside the store (revisiting [OQ-TW5](./tillr-watch.md#OQ-TW5)).** A drain or lander write never blocks `wait` or `seen`, `.tillr/state.db` opens `SQLITE_OPEN_READONLY`, and one watch store serves every mode. `tillr-drain` triage and `tillr-view` read `.tillr/watch.db` for alerts.

   - **B — Keep episodes, overrides and alert events inside `.tillr/state.db` when `--store` is passed.** `tillr-view`, `tillr-drain` and `tillr store` read one file. The code keeps two episode backends, and watcher writes share the store's writer lock.

   <!-- vantage: question id=OQ-GW3 leaning="A (a sidecar watch file beside the store) — treating the store as a read-only source matches 'one source among others', removes writer-lock contention with the drain, and leaves one episode store to maintain." -->

   _Leaning:_ A (a sidecar watch file beside the store) — treating the store as a read-only source matches "one source among others", removes writer-lock contention with the drain, and leaves one episode store to maintain.

   **Answer:**
   > _(empty — fill in when decided)_

---

## Decision Ledger

Rows `R-GW1` to `R-GW4` quote dated statements of the owner and are the only owner rulings. Every
`D-GW*` row is the designer's decision, made from the filed request without the owner, and the
owner may overturn any of them. Slices 1 through 7 (`bdece543`, `98459053`, `8cb9665e`,
`067bb2ce`, `f4dc6cb2`, `d80d59f4`, `94ca672e`) are built on `HEAD`; Slices 8 to 10 are staged in
[`general-agent-watch-plan.md`](./general-agent-watch-plan.md) and held on [OQ-GW1](#OQ-GW1)–[OQ-GW3](#OQ-GW3).

| ID | Ruling / Decision | Date & Actor | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="R-GW1"></a>R-GW1 | **Owner ruling.** Generalize `tillr-watch` at lower priority so any agent can use it for any purpose with or without the rest of `tillr` (*"I want, you can file this as a lower priority, but I want this tiller watch command to be usable by any agent for any purpose that it wants, with or without the rest of tiller. This seems like such a useful thing to have some alerting system for agents. Let's generalize it somehow."*). | 2026-11-21, owner | [§1](#1-requirements) | Slices 1–7 built; `s8`–`s10` held on [OQ-GW1](#OQ-GW1)–[OQ-GW3](#OQ-GW3) |
| <a id="R-GW2"></a>R-GW2 | **Owner ruling ([OQ-TW2](./tillr-watch.md#OQ-TW2)).** Watch rules run no automatic remedy (*"Every single one of these sounds like a fallback to cover an issue. We don't cover issues. We use this to find the issues and fix them."*). | 2026-11-21, owner | [§1](#1-requirements), [§3](#3-principles-and-standing-boundaries) | — |
| <a id="R-GW3"></a>R-GW3 | **Owner ruling.** No silent fallbacks (*"I hate fallbacks... We need deliberate choices, not fallbacks"*, [`D-JL24`](../reference/tillr-judge-and-lifecycle.md#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27)); missing or malformed inputs are reported explicitly. | 2026-11-20, owner | [§1](#1-requirements), [§3](#3-principles-and-standing-boundaries), [§4.4](#44-missing-unreadable-rotated-or-truncated-sources) | — |
| <a id="R-GW4"></a>R-GW4 | **Owner ruling.** Each `tillr` utility has a written contract of what it provides and expects, pinned by fast unit tests (*"all of the Tiller utilities should have a contract. They are separate utilities, so they need to have a defined API and what they expect from others"*, [utility contracts](./tillr-utility-contracts.md#1-the-ruling)). | 2026-11-21, owner | [§1](#1-requirements), [§8](#8-how-the-general-watcher-and-tillr-depend-on-each-other) | Built (`d80d59f4`) |
| <a id="D-GW1"></a>D-GW1 | **Designer's decision; the owner may overturn it.** Split `tillr-watch` along the five couplings (`C1`–`C5`), keeping the six pattern machines, total expression evaluator, 8 KiB bundle, POSIX attachment lock, and `wait` / `seen` flow. **Rejected:** a second watch tool from scratch. | 2026-11-22, designer | [§2.2](#22-the-five-couplings-what-landed-and-what-still-separates), [§11](#11-alternatives-considered) | Slices 1–7 built (`bdece543`..`94ca672e`); `s8`–`s10` held |
| <a id="D-GW2"></a>D-GW2 | **Designer's decision; the owner may overturn it.** Normalize every input into `Observation{Seq, TS, Source, Kind, Fields}` records through the read-only `ObservationSource` interface (`ReadWindow`, `Project`, `WatchTargets`). **Rejected:** hard-coding source branches inside `eval.go`. | 2026-11-22, designer | [§4.1](#41-the-observation-record-and-source-contract) | Built (`bdece543`) |
| <a id="D-GW3"></a>D-GW3 | **Designer's decision; the owner may overturn it.** Ship four passive non-`tillr` sources (`jsonl`, `log`, `git`, `process`) plus general `git_refs` and `process` projections in core (`s3`, `s4`); gate `command` probes on [OQ-GW2](#OQ-GW2) (`s9`); isolate `items`, `charter`, `workflow_selections` and `fixer_checks` in `TillrStoreSource`. **Rejected:** requiring external scripts to convert logs, Git refs or PIDs to JSONL first. | 2026-11-22, designer | [§4.2](#42-non-tillr-observation-sources), [§4.3](#43-projections-without-a-tillr-store) | Passive sources built (`bdece543`, `8cb9665e`, `067bb2ce`); `command` held (`s9`) |
| <a id="D-GW4"></a>D-GW4 | **Designer's decision; the owner may overturn it.** Handle missing files (`source not ready` + parent-dir watch), rotation/truncation (`(dev, ino, byte_offset, epoch)`), partial/malformed lines (`SkippedLines`), and pid reuse (kernel start-time check) explicitly without silent fallbacks. **Rejected:** naive tailing without inode or PID start-time identity. | 2026-11-22, designer | [§4.4](#44-missing-unreadable-rotated-or-truncated-sources) | Built (`bdece543`, `8cb9665e`, `067bb2ce`) |
| <a id="D-GW5"></a>D-GW5 | **Designer's decision; the owner may overturn it.** Extend `[[rule]]` TOML files with optional `scope` (default `"*"`), `[rule.delivery]` accepting `"*"` or `<role>` handles alongside built-in receivers (with `remediation = "auto-item" \| "escalate"` required since `f8a45056`), and `[rule.source]` / `[source.<alias>]`; rules omitting `[rule.source]` default to `TillrStoreSource` under `--store` (preserving all 56 embedded rules in `tools/tillr-watch/rules/`) and are refused without `--store`. **Rejected:** a second incompatible rule syntax. | 2026-11-29, designer | [§5.1](#51-standing-rule-files), [§5.3](#53-how-existing-tillr-rules-keep-their-meaning) | Built (`98459053`, `f8a45056`) |
| <a id="D-GW6"></a>D-GW6 | **Designer's decision; the owner may overturn it.** Provide one-command ad-hoc watches (`add`, `list`, `drop`) in `agent_watches`, with `--once` retiring only on confirmed `seen` (`seen --through <seq>` or `wait --seen-through <seq>`). **Rejected:** retiring `--once` on `shown`. | 2026-11-22, designer | [§5.2](#52-one-command-ad-hoc-watches) | Built (`f4dc6cb2`) |
| <a id="D-GW7"></a>D-GW7 | **Designer's decision; the owner may overturn it.** Persist standalone watch state (including [alert workflow](../reference/tillr-watch-alert-workflow.md) settlement outcomes, `watch_silences`, and external `alert_item_links`) in an explicit `--state <path>` SQLite WAL file with per-owner `delivery_cursors` (`"*"` and `<role>` receivers; `owner != "foreground"` already removed in `3bddc6b6`). **Rejected:** JSON state files and hidden home-directory defaults. | 2026-11-29, designer | [§6](#6-where-episodes-cursors-and-overrides-live), [§11](#11-alternatives-considered) | Built (`98459053`, `f4dc6cb2`); `--store` sidecar held (`s10`) |
| <a id="D-GW8"></a>D-GW8 | **Designer's decision; the owner may overturn it.** Wake any harness through the ordinary `wait` / `wait --follow` process, `WATCH_NOTICE` header (`TILLR_WATCH_NOTICE` preserved in `--store` mode), bounded `<= 8 KiB` bundles, `re-arm:` line and explicit `seen`. **Rejected:** harness-specific wake plugins. | 2026-11-22, designer | [§7](#7-how-an-agent-in-any-harness-is-woken), [§11](#11-alternatives-considered) | Built (`98459053`, `94ca672e`) |
| <a id="D-GW9"></a>D-GW9 | **Designer's decision; the owner may overturn it.** Keep zero `tillr` imports in the general watch engine (`bdece543`), delete the `tillr-drain/drain` blank import in `tools/tillr-watch/main.go`, and validate `tillr` event kinds (including `gate.*`) against provider-pinned contract manifests (`d80d59f4`). **Rejected:** blank-importing other utilities. | 2026-11-29, designer | [§8](#8-how-the-general-watcher-and-tillr-depend-on-each-other), [§11](#11-alternatives-considered) | Built (`bdece543`, `d80d59f4`) |
| <a id="D-GW10"></a>D-GW10 | **Designer's decision; the owner may overturn it.** Align exit codes to `0..5` (`0` ok/notices, `1` quiet timeout or lint findings, `2` usage, `3` incompatible/store error, `4` external I/O/Git, `5` internal), updating `SKILL.md` and [the tillr-watch contract](./tillr-utility-contracts/tillr-watch.md) in the same commit (`94ca672e`). **Rejected:** keeping exit `2` on quiet timeout. | 2026-11-29, designer | [§8](#8-how-the-general-watcher-and-tillr-depend-on-each-other) | Built (`94ca672e`) |
| <a id="D-GW11"></a>D-GW11 | **Designer's decision; the owner may overturn it.** Place this design and its build slices behind the drain's own reliability work on [the tillr roadmap](../tillr/roadmap.md) (entry 68), honoring `R-GW1`. | 2026-11-22, designer | [§1](#1-requirements), [§9](#9-the-build-in-slices-that-each-land-alone) | — |
| <a id="D-GW12"></a>D-GW12 | **Designer's decision; the owner may overturn it.** Cut the build into ten independently landable slices ([§9](#9-the-build-in-slices-that-each-land-alone) and [`general-agent-watch-plan.md`](./general-agent-watch-plan.md)), with Slices 1 through 7 built (`bdece543`, `98459053`, `8cb9665e`, `067bb2ce`, `f4dc6cb2`, `d80d59f4`, `94ca672e`) and Tasks `s8` to `s10` held on [OQ-GW1](#OQ-GW1)–[OQ-GW3](#OQ-GW3). | 2026-11-29, designer | [§9](#9-the-build-in-slices-that-each-land-alone) | Slices 1–7 built; `s8`–`s10` held |
