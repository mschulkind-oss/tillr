---
title: "The item graph's record is a log per item, written by one process"
status: in-review
stage: DESIGN
tags:
  - tillr
  - storage
  - graphs
  - drain
  - design
summary: "A proposal for the store the item graph needs. One process applies every write; the record is an append-only log per item, in which a change and its event are the same line; SQL becomes a rebuildable index nothing waits on. The rest of tillr sees a narrow interface with no way to run its own code inside a write, so the structure behind it can change again. All four S1 usage faults, the narrow graphstore package (S2), and Trials 1 to 6 (docs/reference/tillr-storage-trials.md) are now built on HEAD, unblocking OQ-TS1 for the owner's ruling."
next: "Rule OQ-TS1 using the measured Trial 1 to 6 results in docs/reference/tillr-storage-trials.md (stop at S2 behind graphstore, or proceed to S4 per-item logs); OQ-TS3 stays blocked on OQ-TS1 and is withdrawn if S2 is chosen. Tasks t1 to t4 of tillr-storage-plan.md are built (t3 retired from active dispatch under D-TS11); tasks t5 to t7 remain held on OQ-TS1 and OQ-TS3. The designer's decisions D-TS1 to D-TS11 and OQ-TS2 await the owner's review."
depends-on:
  - tillr-graph-is-the-path.md
  - ../reference/store-checkpoint-restart.md
---

# The item graph's record is a log per item, written by one process

**Status:** 2026-12-03, verified at `145af3e43e19`. All four usage faults of
[Section 9.1](#91-what-is-fixed-first-whatever-is-ruled) are built (`publishLanding`, `c0aeaa95`,
`52213689` / `t1`, and `ba0854e6` / `t2`), the narrow `tools/tillr/graphstore` package and
conformance suite are built (`eda4a3df` / `t3`), and Trials 1 to 6 of
[Section 10](#10-trials-owed-before-building) ran on a verified healthy btrfs file system
(`984a6b76` / `t4`) and are recorded in [`tillr-storage-trials.md`](../reference/tillr-storage-trials.md)
(`CURRENT`, verified at `fe64192683ca`). Every multi-record act in
[the graph design](./tillr-graph-is-the-path.md) is walked in
[Section 4.2](#42-does-the-model-need-a-write-across-two-items), and all 69 tables of `state.db`
at `cff6605765d3` are classified in [Section 9.3](#93-how-existing-state-is-carried-over).
With `t1` to `t4` landed, [`OQ-TS1`](#OQ-TS1) is now open for the owner's ruling while `t5` to `t7`
in [`tillr-storage-plan.md`](./tillr-storage-plan.md) wait on [`OQ-TS1`](#OQ-TS1) and
[`OQ-TS3`](#OQ-TS3). The `D-TS` rows of the ledger (and [`OQ-TS2`](#OQ-TS2)) are the designer's decisions,
not owner rulings; the owner may overturn any of them.

> **In short.** The model already says a graph is a history, so the record should be that history: one append-only log per item, where a change and its event are a single line. One process applies every write, which turns the fog-of-war checks and every cross-item check into ordinary code with nothing to lock. SQL survives as an index that can be deleted at any moment.

**Why it matters.** The store's failures fall in three classes: SQLite's one-writer file lock under many processes, how tillr uses the file, and the file system. Usage faults are fixed at their cause, whatever the structure. What a structure can add is to make the next one impossible: an interface through which no caller can do slow work inside a write.

**The shape.** Four parts: a narrow interface with no caller code inside a write; one writer process, which is whoever holds a kernel lock; a log per item plus one for the queue; and derived indexes that nothing on the write path reads.

**Cost.** tillr owns a small storage layer instead of borrowing one. Every write call site is rewritten onto the interface, and the checkpoint machinery (`tools/tillr/store/checkpoint.go` and its tests) is deleted. Ad hoc SQL against the record is lost; it remains against the index.

**Start at [Section 5](#5-the-recommended-structure)**, the structure. [Section 4](#4-the-structures-against-the-needs) is why, and [Section 11](#11-what-would-change-the-recommendation) is what would change it.

**Needs your ruling:** [OQ-TS1](#OQ-TS1). **Blocked:** [OQ-TS3](#OQ-TS3), until [OQ-TS1](#OQ-TS1) decides whether a single writer is built. **Decided by the designer, for the owner's review:** [OQ-TS2](#OQ-TS2).

**Reads with:** [the measured storage trials](../reference/tillr-storage-trials.md) (Trials 1 to 6 across A, B and L on a verified healthy btrfs file system), [the companion implementation plan](./tillr-storage-plan.md) (`t1` to `t4` built; `t5` to `t7` held on [OQ-TS1](#OQ-TS1) and [OQ-TS3](#OQ-TS3)), [the graph design](./tillr-graph-is-the-path.md) (the model this store serves; its Section 10 lists the needs), [store checkpoint restart](../reference/store-checkpoint-restart.md) (bounded `readFence` WAL restart on today's SQLite store), [the store contention reference](../reference/tillr-store-contention.md) (the residual limit in landing), [the store's own reference](../../tools/tillr-store/README.md) (today's checkpoint scheme, which S4 deletes if chosen).

---

## 1. The verdict

**What no structure fixes.** A write lock held while a process does other work (moves a git ref, scans history, computes a plan) makes every other writer wait. That is a usage fault. One writer process does not remove it: the writer would block in the same place, and every other write would queue behind it. The repair is to do nothing else under the lock, which is the owner's standing rule (minimal work under locks; every lock failure gets a root cause and a fix). None of the usage faults of [Section 9.1](#91-what-is-fixed-first-whatever-is-ruled) is a reason for any structure here.

**A status command is a read.** It needs no write lock, and a writer does not block it.

**What the trials settled once the usage faults were fixed.** All four usage faults of
[Section 9.1](#91-what-is-fixed-first-whatever-is-ruled) and the narrow `graphstore` interface
(`tools/tillr/graphstore`, `eda4a3df`) are now built, and Trials 1 to 6 ran on a verified healthy
btrfs file system ([`tillr-storage-trials.md`](../reference/tillr-storage-trials.md)):

- **Today's shape (`A`) had zero lock errors.** Across 3,600 burst writes, 3,000 20-way claims,
  and 150 random `SIGKILL` rounds under heavy host load (1/5/15-min load averages 100/57/39),
  `A` recorded `0` lock errors, `0` other errors, `0` double claims, and `0` lost acknowledged
  writes. That satisfies [Section 11](#11-what-would-change-the-recommendation)'s pre-committed
  stop condition: stop at **S2** (the narrow `graphstore` interface over today's SQLite file).
- **One writer over SQLite (`B` / S3) was slower than both `A` and `L` on every Trial 1 workload**
  (10,548 ms vs 3,934 ms / 2,138 ms burst; 38,526 ms vs 12,834 ms / 2,495 ms 20-way claim race;
  67.5 ms vs 43.3 ms / 0.1 ms throwaway test stores; 3.35 GiB at 100× volume), so `B` is no
  longer an attractive stopping point on its own.
- **One writer over per-item logs (`L` / S4) passed all six trials with zero violations**
  (0 lock errors, 0 double claims, 0 lost writes, 0 Trial 3 cross-item counterexamples across 46
  kill points, 200/200 Trial 5 crash recoveries, clean Trial 6 cross-namespace exclusion) and
  was materially faster and smaller than `A`: **0.1 ms / 354 B** vs **43.3 ms / 894 KB** per
  throwaway test store, **2.5 s** vs **12.8 s** on the 20-way claim race, **2.1 s** vs **3.9 s**
  on the burst workload, and **15.8 MiB** at 100× volume (with 614.5 ms cold start at 10,000
  items / 50,000 events).

**What remains for the owner ([OQ-TS1](#OQ-TS1)).** Because lock errors are gone in Trial 1, the
choice is no longer about SQLite lock failures. It is whether to **stop at S2** (keep
multi-process SQLite behind `graphstore` and retire S3/S4) or **proceed to S4** for throwaway
test-store speed, 5× faster contention, single-representation logs, and item-scoped fault
isolation at the cost of owning the log layer, the writer daemon ([OQ-TS3](#OQ-TS3)), and
migrating existing tables.

**The proposal, if [OQ-TS1](#OQ-TS1) chooses S4:**

1. **The interface comes first and is already built.** `tools/tillr/graphstore` (`eda4a3df`) puts
   every write behind a narrow interface with no caller code inside a write, so the structure
   behind it can change without rewriting callers again.
2. **One process writes.** Not to cure a lock held too long, but because the model's cross-item
   checks (a lane used once, a premise on another item's node) become reads of that process's
   memory instead of locks across files.
3. **The record is a log per item**, with one more log for the queue (plus `watch.jsonl` and
   `intake.jsonl` per [`D-TS10`](#D-TS10)). The logs pass every graph-design need with less
   machinery, 430× faster test stores, no flush on the write path, and a fault that stays inside
   one item.
4. **Migration cost is stated, not used as a reason.** Under the graph design most of today's
   tables stop existing, so their SQL is rewritten once whatever is chosen. The choice is only
   what it is rewritten into.

## 2. What the store must do

### 2.1 Standing constraints and owner rulings

Rows with verbatim dated owner words are owner rulings; rows inherited from the repository's 2026-11-16 and 2026-11-18 baselines without a verbatim quote on file are standing constraints that the owner may confirm or overturn.

| Requirement | Provenance and repository anchor |
| :--- | :--- |
| **No fallbacks anywhere.** One storage path per stage, with no silent fallback write path when a writer is absent or unhealthy | Owner ruling [`R-TW-DR2`](./tillr-watch/decision-record-files.md#R-TW-DR2), 2026-11-16: `"Explicitly, we NEVER want fallbacks anywhere in this project."` |
| **Hand-ordered queue state lives in the store, never a tracked Git file** | Owner ruling [`OQ-PR13`](../tillr/decision-provenance-review.md#decision-ledger), 2026-11-20: `"database only"` |
| **Execution data belongs directly to its node, and an item's plan may run writing nodes in parallel** | Owner ruling [`R-GP1`](./tillr-graph-is-the-path.md#decision-ledger), 2026-11-23 |
| **Durability survives a process kill, not a power loss.** Every acknowledged write survives the death of any or all processes. A machine crash may lose the last 30 to 60 seconds of writes, and that is accepted | Standing baseline from 2026-11-16 (no verbatim quote on file; owner may overturn): `tools/tillr/store` opens SQLite with `synchronous=NORMAL` ([`tools/tillr-store/README.md`](../../tools/tillr-store/README.md#who-waits-behind-each-flush)) |
| **A lock failure gets a root cause and a fix, never a retry or a longer wait; minimal work under a lock; no time limit fails work; no test depends on load** | Standing baseline (`store.CheckIO` in `tools/tillr/store/ioguard.go`; no verbatim quote on file; owner may overturn) |
| **The loop never stops on one item's condition** | R6 of [the graph design](./tillr-graph-is-the-path.md#1-the-direction-and-the-rules) |
| **The drain's container may kill every process at once, and recovery needs no hand repair** | How the drain is run |
| **Tests create thousands of throwaway stores** | The test suites |
| **State is inspected through the command line and the Observatory view** | Standing surface (`tillr store`, `tillr view`, `tillr trace`) |

The first row decides more than it seems to. A store that needs no flush before it acknowledges has no reason to wait on the file system's slowest operation at all, so the design rule is stronger than "do not hold a lock across a flush": **the write path never calls a flush.**

### 2.2 What the graph design needs

[Section 10 of the graph design](./tillr-graph-is-the-path.md#10-storage) lists eight needs. They are taken one by one in [Section 4.1](#41-need-by-need). Two more come from the rest of that document: a store-wide order with a cursor, for the view and for replay; and reads that never block a writer.

### 2.3 What today's store does, and where it fails

One SQLite file holds every table. Every tillr program opens the file, and callers compose their own write transactions through one primitive that takes the write lock, runs the caller's function, and commits. The committed write rate is low (a few landings an hour) while the rate of opens and probes is high.

Its failures, by cause:

| Cause | Examples |
| :--- | :--- |
| SQLite's one-writer lock and its log restart, under many processes | A read-then-write transaction refused at once; a closing program checkpointing the log; the next writer flushing a restarted log inside the lock |
| tillr's usage | Git work inside a landing's write; a migration transaction on every open; a fold of the whole event log inside a planning write; an unindexed poll that keeps a reader slot busy so no checkpoint can finish |
| The file system | A flush that takes seconds under load |

Most of the first row is reachable only when a slow flush sits inside the lock. The checkpoint machinery exists only to move that flush.

## 3. What was measured

Four structures were prototyped behind one Go interface (claim a node, append an event, read an item, list ready nodes, audit) and run through one workload: one loop process, 20 lane processes writing in bursts, and 5 short command processes a second, for 60 seconds. The prototypes are not in the repository.

| Id | Structure |
| :--- | :--- |
| A | Today's shape: every process opens one SQLite file, write-ahead log, no flush per commit |
| B | One daemon owns the same SQLite file; clients send it requests over a unix socket; a client that finds none starts one |
| C | One append-only log file per item; a writer holds a kernel lock on that log for one `write`; no SQLite. C-sync adds a flush before each acknowledgement |
| D | PostgreSQL, rootless, unix socket; one stored function per write. D-async turns off the wait for the flush |

> [!NOTE]
> **Replaced by repository trials.** No timing from those pre-repository runs may rank the
> structures: the file system under them was later found faulty and each variant ran once in
> sequence. Those runs still eliminated **C** (multi-process logs without a writer) and **D**
> (PostgreSQL) on non-timing grounds below. Structures **A**, **B**, and **L** were then built
> behind `tools/tillr/graphstore` in [`tools/tillr-store/trials`](../../tools/tillr-store/trials/)
> (`984a6b76`) and measured across all six trials on a verified healthy btrfs file system on
> 2026-11-30 ([`tillr-storage-trials.md`](../reference/tillr-storage-trials.md), `CURRENT`,
> verified at `fe64192683ca`).

What the earlier pre-repository runs showed that did not rest on timing:

- **Exactly once.** With 20 processes each trying to claim the same 1,000 nodes, no variant recorded a double claim. A claim made against a revision that had since moved was refused in every variant.
- **Kills.** With 8 writers and any server sent SIGKILL in random order, 50 times, A, B, C, C-sync and D lost no acknowledged write. D-async lost about 15,855 of 1,544,382.
- **B:** 17 of 21 processes started a daemon in the first second and 16 lost the lock and exited.
- **C:** no write can span two items; listing ready nodes costs a directory read and a `stat` of every log. Its kill result rests on the page cache, which survives a process kill; its torn records were injected (46, all repaired by the next writer), not natural.
- **D:** PostgreSQL refuses to run as root, and the drain's container runs as uid 0 in a user namespace, so it needed a mapped uid and a preloaded library. After a kill its next start failed with "pre-existing shared memory block is still in use" in 14 of 50 rounds, and a wrapper had to start it again until it stayed up.

**What the repository trials (`tillr store trials`, 2026-11-30) measured across A, B, and L:**
three interleaved rounds on a verified healthy btrfs file system (under host load 100/57/39)
recorded **zero violations** across all six trials:

- **Trial 1 (burst, 20-way race, 150 kills, test stores, 1×/10×/100× startup):** `A`, `B`, and `L`
  all recorded `0` lock errors, `0` double claims, `0` lost acknowledged writes, and `0` gaps.
  Medians: burst `A` 3,934 ms, `B` 10,548 ms, `L` 2,138 ms; 20-way claim race `A` 12,834 ms,
  `B` 38,526 ms, `L` 2,495 ms; throwaway test stores `A` 43.3 ms (893,856 B), `B` 67.5 ms
  (893,882 B), `L` 0.1 ms (354 B); startup at 100× (10,000 items / 50,000 events) `B` 33.7 ms
  (3.35 GiB on disk), `L` 614.5 ms (15.8 MiB on disk).
- **Trials 2 to 6:** `0` second writers across all six stuck-writer scenarios (`SIGSTOP`, blocked
  `write`, in-check spin), with 37–74 ms restart and direct `L` log reads succeeding while stopped;
  `46/46` cross-item kill points converged with `0` counterexamples on `L` and `B`; `900/900`
  events delivered in order to out-of-process Go readers; `200/200` simulated crash cuts recovered
  to a prior consistent state (and `200/200` refused without cutting when `boot_id` was unchanged);
  and `CLONE_NEWPID` cross-namespace exclusion and mismatch reporting passed (`100/100` writes).

**Still not run:** a real host-vs-container run across separate mounts (the command is documented
in [`tillr-storage-trials.md`](../reference/tillr-storage-trials.md#trial-6-across-pid-namespaces)),
the watch-state alert-ID check inside Trial 3 (watch state is outside `graphstore`), power loss,
a shared SQLite index over the logs, and more than 20 concurrent agents.

## 4. The structures against the needs

### 4.1 Need by need

Three structures are compared: **B**, one writer over SQLite; **D**, PostgreSQL with its flush on, since without it acknowledged writes were lost; and **L**, the structure of [Section 5](#5-the-recommended-structure), one writer over a log per item. **A** (today's multi-process SQLite behind `graphstore`), **B**, and **L** have all been trialed whole in [`tillr-storage-trials.md`](../reference/tillr-storage-trials.md).

| Need | B: one writer, SQLite | D: PostgreSQL | L: one writer, a log per item |
| :--- | :--- | :--- | :--- |
| **A change and its event are one atomic write** | Two rows in one transaction | Two rows in one transaction | One line. There is no second thing to be atomic with |
| **An ordered history for each item** | A query by item | A sequence per item, taken under the item's row lock | The file, in order |
| **A claim happens exactly once** | 0 doubles | 0 doubles; every winner waits on a flush | 0 doubles in C. Under one writer the check is in memory and the race cannot arise |
| **Compare against the revision read** | Refused when stale | Refused when stale | Refused when stale |
| **Kill safety** | No acknowledged write lost | None lost, once a wrapper restarted the server until it stayed up | None lost for the file layer; a torn tail is cut by the next writer |
| **No git, file or process work inside a write** | True only if callers cannot run code inside a transaction, which is the interface's doing and not SQLite's | The same | The same; a write is one `write` call of one line |
| **A store for a test costs almost nothing** | A file and a schema per store | A database on a server every test then depends on | A directory |
| **Premises are checked in the same write** | In the transaction | In the stored function | In the writer, before the one line is appended; nothing else can write between |
| **A store-wide order and cursor** | Free with one writer | Not free: a sequence number can commit out of order, so a reader can skip a row unless appends are serialized | A sequence number the writer stamps on every line |
| **No flush on the write path** | Not quite: after a checkpoint the next write restarts the log and flushes its header, and with one writer everyone queues behind it | No: removing the flush lost acknowledged writes | None anywhere |
| **Inspection** | `sqlite3`, read-only | `psql` | The item's log is text; cross-item questions go to the index |
| **CLI and external readers** | Go library + JSON subcommands (`tillr store`, `tillr trace`, `tillr view`) | Mature clients, plus server dependency | Go library + JSON cursor subcommands (`no-python` gate check keeps all repository tools in Go) |
| **A fault stays in one item** | One file; a damaged page is everyone's | One server; its failure to start is everyone's | A damaged log is that item's |

**Where "in the same write" is weakest.** In B and D the check and the change share a transaction the engine enforces. In L they share a critical section the writer enforces: one process, one request at a time, check then append. That is as strong as the transaction only while exactly one process holds the writer lock, so the lock is the thing to test hardest ([Section 10](#10-trials-owed-before-building), trial 2).

### 4.2 Does the model need a write across two items?

C has none, and L keeps that limit on purpose. With one writer, the question splits into two that have different answers.

**A check across items needs no cross-item write.** The writer holds every open item's graph in memory, so "is this lane already running a node of another item" or "does another item's edge hold this node as a premise" is a read of its own memory, made in the same critical section as the append.

**An effect across items is two steps in the graph design already.** An ending is data, and the policy function adds what the graph lacks, with the property that applying a result and evaluating again returns nothing. Walking every multi-record act across [the graph design](./tillr-graph-is-the-path.md) ([Section 3.7](./tillr-graph-is-the-path.md#37-the-item-branch-and-the-latest-trunk), Sections 6 to 13) and `tools/tillr-item` confirms that every cross-item or item-and-queue act decomposes cleanly into single-log appends ordered so a kill between them is idempotent on retry:

| Act | First write | Second write | A kill between them leaves |
| :--- | :--- | :--- | :--- |
| **A landing** ([graph §3.1](./tillr-graph-is-the-path.md#31-node-kinds)) | The land node is claimed in the item's log. The lander moves the git ref with no store write open | The node's ending `landed`, with the trunk commit | A claimed node with no ending: an exception. The node resumes, finds the ref already moved, and writes the ending |
| **Close against land** | Closing is a transformation of the same item's graph | — | Nothing: one write. It is refused while a land node is claimed |
| **Running-agent limit and checkout ownership** ([`R-GP1`](./tillr-graph-is-the-path.md#decision-ledger), [`R-GP2`](./tillr-graph-is-the-path.md#decision-ledger)) | The claim names its node (and per-node checkout when parallel) in that item's log | — | Nothing: one write. Running-agent occupancy is derived in memory from claimed nodes |
| **Filing an item with an `after` prerequisite** (`tillr item request --after`) | `Create an item` in the waiting item's log carrying its `after` list | `Change the queue` in `queue.jsonl` placing its rank | An open unranked item; retry with the same `request_id` places it once, and `List ready nodes` evaluates `after` against open item graphs in memory |
| **Splitting an item into parts** (`tillr item split`) | `Create an item` for each child part (naming `split_from`) and `Change the queue` | `Revise an item` / ending on the parent item's log | Child logs created with deterministic part IDs while the parent is still open; retry skips existing part IDs by `request_id` and finishes closing the parent |
| **An inter-item edge or queue-plan proposal** ([graph §8.1](./tillr-graph-is-the-path.md#81-the-queue-planner)) | The planner node's `End` in its item log (or direct planner call) | A line in `queue.jsonl` naming both items and the facts read (`request_id` bound to the ended node) | An ended proposal not yet applied to `queue.jsonl`, which the next pass applies once |
| **Proof failure -> automatic revert or mechanic item** ([graph §8.2](./tillr-graph-is-the-path.md#82-proof-and-a-red-trunk)) | Proof ending recorded in `queue.jsonl` (and trunk revert ref move if `auto_revert` passes) | Either `Revise` / return on the reverted item's log, or `Create an item` (`items/<fixer>.jsonl`) + `Change the queue` | Unanswered proof fact in `queue.jsonl`; the coordinator re-evaluates and completes the revert receipt or mechanic placement once by `request_id` |
| **Early design landing and companion sync** ([graph §3.7](./tillr-graph-is-the-path.md#37-the-item-branch-and-the-latest-trunk), [early design landing](./tillr-early-design-landing.md)) | Early commit on trunk, then `Fact` / `End` on the design item's log | `Create an item` per synced companion task, then `Change the queue` | Synced trunk commit whose companion tasks are created idempotently on the next `tillr item sync` pass |
| **Hoisting a dispatched child subagent** ([graph §9](./tillr-graph-is-the-path.md#9-subagent-hoisting)) | `Create an item` on the new child log (or intra-item node transform under `R-GP1`) | `Note` on the parent's running node naming the hoisted child | Child exists without parent note; retry with the same `request_id` reuses the child and records the parent note |
| **Filing a request linked to a watch alert** (`tillr item request --alert`) | Writer verifies the alert ID in watch's in-memory episodes before any write, then appends `Create an item` (carrying `linked_alerts`) | Link record appended to `watch.jsonl` | Invalid alert IDs fail before step 1 with zero writes; a kill before step 2 leaves `linked_alerts` on the item log, which rebuilds `alert_item_links` and completes on retry |

So the model needs no multi-item atomic write. Trial 3 ([`tillr-storage-trials.md`](../reference/tillr-storage-trials.md#trial-3-acts-that-touch-two-items-or-an-item-and-the-queue)) exercised all ten rows above across 46 kill points on both L and B with **0 counterexamples** (the watch-state alert-ID check before step 1 was not exercised because watch state is outside `graphstore`). The single-store-log fallback ([Section 8](#8-alternatives-inside-the-recommendation)) was not needed.

### 4.3 The verdicts

| Structure | Verdict |
| :--- | :--- |
| **A — many processes, one SQLite file (behind `graphstore`, S2)** | **Live option A in [OQ-TS1](#OQ-TS1).** Trial 1 recorded `0` lock errors, `0` double claims, and `0` lost writes under host load 100/57/39 once `t1` and `t2` landed, meeting [Section 11](#11-what-would-change-the-recommendation)'s stop condition. Costs slower/larger test stores (43.3 ms / 894 KB vs L's 0.1 ms / 354 B) and 5× slower 20-way contention (12.8 s vs 2.5 s) |
| **B — one writer over SQLite (S3)** | **No longer attractive as a stopping point.** Removes cross-process lock failures by construction, but Trial 1 measured it slower than both A and L on every workload (10.5 s burst vs 3.9 s A / 2.1 s L; 38.5 s claim race vs 12.8 s A / 2.5 s L; 67.5 ms test store; 3.35 GiB at 100×). Useful only as an optional stepping stone if S4 is chosen |
| **C as trialed — many processes, a log per item, no writer** | Rejected. It has no daemon to go wrong, which is a real merit in a container. But every cross-item check then needs several file locks taken in order, the store-wide sequence needs a lock every write holds, and every short command rebuilds the cross-item picture for itself |
| **D — PostgreSQL** | Rejected. It buys concurrent writers for a workload that commits a few times a minute. The price is a flush on every commit (or lost writes), a server that failed to restart after a kill until a wrapper insisted, a preloaded library to get past its refusal of uid 0, a server all tests share, and a data migration at each major version |
| **Other servers** (Redis or Valkey, NATS JetStream, etcd, FoundationDB, a durable-execution engine) | Rejected from a survey, without trials. Each replaces the relational record with keys or streams, so each costs the same rewrite as L, and adds a server, a flush policy to get right and a lifecycle |
| **Other embedded engines** (LMDB, bbolt, DuckDB, the SQLite branches with two logs or concurrent writers) | Rejected from a survey. LMDB and bbolt have one writer too; DuckDB allows one writing process; the SQLite branches are not in any Go driver |
| **L — one writer over a log per item, SQL as a derived index (S4)** | **Live option B in [OQ-TS1](#OQ-TS1).** Passed all six trials with `0` violations and beat A and B on burst (2.1 s), 20-way claims (2.5 s), test stores (0.1 ms / 354 B), and 100× disk size (15.8 MiB), at the cost of owning the log layer, writer daemon ([OQ-TS3](#OQ-TS3)), 614.5 ms 100× cold start, and migrating existing tables |

> [!WARNING]
> "One writer over SQLite keeps the callers' SQL" is true only if the daemon accepts SQL and lets a caller hold a transaction open across requests. That keeps the fault this design exists to remove: a caller doing slow work inside a write, now with a socket in the middle and a killed client to clean up after. A daemon with a narrow interface costs the callers the same rewrite as the logs do.

### 4.4 What each structure does to the files that write SQL

| Structure | What happens to them |
| :--- | :--- |
| A, or B with SQL passed through | Unchanged. The write primitive that runs caller code under the lock stays |
| D | Every statement is ported off SQLite's dialect (`PRAGMA`, `INSERT OR IGNORE`, `json_extract`, abort triggers), and every test helper that opens a path opens a server instead |
| B with a narrow interface, or L | Every write call site is rewritten as a call on the interface. Reads in the loop become interface reads. Reads in the view and the evidence tools stay SQL, against the index |

The graph design changes the baseline for all three rows. Runs, dispatches, retries, holds, landing attempts and node runs become nodes of item graphs, so the SQL over those tables is rewritten by that design's steps whatever the store is. What this design adds is the direction of the rewrite: onto the interface, once.

## 5. The recommended structure

### 5.1 The words

- **The writer** *(coined here)*: the one process that applies writes to a store. It is whichever process holds the store's writer lock, a kernel `flock` on a file in the store directory, which the kernel releases when the holder dies. It is not the loop, and it is not "the owner", which in tillr's documents means the person.
- **An item log** *(coined here)*: the append-only file holding one item's history, one text line per record. It is the record of that item; nothing else is.
- **The queue log** *(coined here)*: one more log of the same form for what belongs to no single item: the list of items, the rank, the inter-item edges, and the facts the policy function is permitted to read.
- **The store sequence** *(coined here)*: a number the writer stamps on every line, increasing by one across all logs. It is the cursor readers resume from. It is not an item's revision, which counts accepted changes to that item's graph only.
- **A derived index** *(coined here)*: any file built from the logs to answer a question faster. It can be deleted at any time and rebuilt. It is never the record.

### 5.2 The record

- **One line is one record:** a JSON object ending in a newline, carrying its kind, its store sequence, the item's revision after it, the request id that caused it, and a check value over the rest. Text, so that `rg`, `tail` and `jq` read it.
- **What a record holds:** a transformation (nodes and edges added, replaced or removed, with the rule and the facts read); a claim; an ending; a refusal with its reason; or bookkeeping for a running node (a process segment, an exception, a progress note, a hoisted child). Under [`R-GP1`](./tillr-graph-is-the-path.md#decision-ledger), execution data belongs directly to its node, and when an item's plan runs writing nodes in parallel (`D-GP16`), their claims, notes and endings append interleaved lines naming their `node_id` to that item's single log, serialized by the writer. Bookkeeping and refusals do not advance the item's revision.
- **Large content is not in the log.** Briefs, transcripts and outputs stay files beside the store, and a record names them by content hash. A record over 1 MiB is refused.
- **Liveness is not a record.** A running node's holder is known by a kernel lock the runner holds for as long as it lives, so there is no heartbeat row to rewrite every few seconds and nothing to expire when every process dies at once. An interruption is a record, because it is read afterwards.
- **A format version** is the first line of every log. A log written by a newer program is refused by an older one, as today's schema version is.

### 5.3 What a write does

One request at a time, the writer:

1. **Looks up the request id.** If that request was already applied, it returns the answer it gave then. This is what lets a client send a request again after a lost connection.
2. **Checks.** The staleness comparison and the ten refusals of [Section 4.3 of the graph design](./tillr-graph-is-the-path.md#43-what-the-store-refuses) are pure functions of the graph in memory and the change. A refusal is appended as a refusal record and returned.
3. **Appends one line** to one log with a single `write` call, and updates its memory.
4. **Answers** with the new revision and store sequence.

It never calls a flush, never runs a command, never touches git, and never waits on anything but that `write`. A caller has no way to put code between steps 2 and 3, which makes "no git, file or process work inside a write" a property of the interface instead of a rule to remember. The fog checks are written once as pure functions and are the same code in every structure this design passes through.

### 5.4 Reads

- **The loop reads from the writer:** the graph of an item, the ready nodes, the queue. These are answers from memory at a stated store sequence.
- **Anything may read an item's log directly**, without the writer and without a lock: a reader takes complete lines and ignores an incomplete last one. So an item page and a command that shows an item work while the writer is busy, stuck or absent, and no reader can hold anything a writer needs.
- **Store-wide reads** (events since a cursor, the head sequence, wait until the head passes a number) come from the writer. The head is the cheap change signal the view polls for.
- **Out-of-process CLI and shell readers** (`tillr-trace`, `tillr-view`, operator `jq` scripts) read through Go commands that print JSON over the cursor or item logs; no Python files exist in the repository (`tools/gate/checks/no-python.json`).

### 5.5 Kills, and a machine crash

- **A process kill** leaves every acknowledged line in the page cache and at most one torn last line in one log. The writer cuts a torn tail when it next opens that log. Nothing else is needed, and nothing is left locked, because every lock is the kernel's.
- **A machine crash** is outside the durability requirement, but recovery must still need no hand repair. Each log may have lost a different amount, so the surviving lines can have a gap in the store sequence: a later line kept in one log, an earlier one lost from another. At its first start after a boot (it records the kernel's boot id), the writer finds the first missing sequence number, moves every line above it into a side file, and reports what it moved. The store is then a consistent earlier state. This is the last seconds the ruling already accepts losing.
- **A damaged line that is not at a tail** is a defect of that log only. The item is shown as damaged with the line's position, the writer refuses writes to it, and every other item drains.

### 5.6 The writer's life

- **Starting.** A client that cannot connect to the socket in the store directory starts the writer detached and connects when it is listening. Any number may start one at once; all but the holder of the lock exit at once.
- **At start** the writer takes the lock, removes a socket left by a dead predecessor (safe, because it holds the lock), reads the logs, cuts torn tails, and listens. It reads every log; [Trial 1](../reference/tillr-storage-trials.md#writer-startup-against-volume) measured start-to-first-answer at 37.0 ms (1×, 100 items), 96.1 ms (10×, 1,000 items), and 614.5 ms (100×, 10,000 items / 50,000 events), and a derived list of finished items may let it skip them if needed.
- **Stopping.** It exits after 60 seconds with no client connected, a setting. It needs no clean shutdown and has none.
- **In a test** the writer runs inside the test process on a temporary directory, with no socket. It is the same code holding the same lock.
- **Waiting is never a failure.** A client waits for the writer with no time limit and says what it is waiting on. What may be done about a writer that has stopped answering is [OQ-TS3](#OQ-TS3).
- **Host and container** share the store directory and one kernel, so the lock and the socket work across them. Process ids do not, so a client on one side cannot signal a writer on the other; it can only wait and say so. [Trial 6](../reference/tillr-storage-trials.md#trial-6-across-pid-namespaces) verified this across `CLONE_NEWPID` namespaces (`100/100` writes, `flock` excluded a second writer, client detected the namespace mismatch and refused to signal pid 1); a real host-vs-container run is documented there and not yet run.

### 5.7 Failures and edge cases

| Case | What happens |
| :--- | :--- |
| An empty store | Valid. The head is 0 and there is nothing ready |
| An item with no nodes | Valid |
| A request for an item that does not exist | Refused with that reason |
| The same request sent twice | The first answer, both times |
| Two requests for one item from one revision | The second is refused as stale and the caller recomputes |
| The disk is full | The writer cuts the log back to its length before the write and refuses with that reason. Reads continue. The loop shows one named wait for the whole store, whose mover is the person |
| The store directory's path is too long for a unix socket (107 bytes) | The writer refuses to listen and says why; the in-process form still works |
| A record kind this program does not know | That log is refused as newer than the program |
| A plain copy of the directory taken while the writer runs | Opened like a machine crash: cut to the first gap. A backup command asks the writer to copy at one store sequence instead |

## 6. The interface the rest of tillr sees

The interface is in the graph design's words and names no engine. Every write carries a request id chosen by the caller and returns the item's new revision and the store sequence, or a refusal with a reason.

| Call | What it does | Refused when |
| :--- | :--- | :--- |
| **Transform an item's graph** at the revision read, with the rule and the facts read | Adds, replaces or removes nodes and edges in fog | Stale revision; any of refusals 1 to 6, 9 and 10 of the graph design |
| **Claim a node** at the revision read, with its premises and what the scheduler chose | Fixes the node. Exactly one caller wins and the loser is told who did | The node is not in fog, a source is not done, the lane is in use, or the revision is stale |
| **End a node** with its ending | Makes the node done | It has an ending, or the cause is not in its kind's list |
| **Note against a running node** | Records a segment, an exception, a progress note or a hoisted child | The node is not running |
| **Create an item**, and **revise an item's definition** | Starts an item's log; records the definition in force | The id exists; the revision is stale |
| **Change the queue** at the queue revision read, with the item facts read | Sets rank; adds or removes an inter-item edge | Stale; the edge would constrain a claimed node |
| **Record a fact** | Appends a fact the policy function may read, such as a backend's reopening time | The fact's kind is not declared |
| **Read an item** at a revision, the latest by default | The graph, its revision and the store sequence | — |
| **List ready nodes**, up to a limit | Nodes in fog whose sources are done and which no inter-item edge holds, in rank order | — |
| **Read the queue** | Items, rank, inter-item edges, lanes in use | — |
| **Events since** a store sequence; **the head**; **wait past** a sequence | The cursor reads | — |

**What replaces direct SQL.** A caller that opens a write transaction and runs statements inside it makes one of the calls above instead. There is no call that takes a function, a statement or a transaction. A caller that reads tables to decide something asks for the graph and decides in its own memory. A caller that reads to display or to analyze (the view, the evidence tools, `tillr-trace`) reads a derived index with SQL, or the cursor.

**What this leaves out on purpose.** The interface has no write across two items ([Section 4.2](#42-does-the-model-need-a-write-across-two-items)), no way to change a fixed field, and no way to record liveness.

## 7. Derived data

Three rules, for the view's index and any later one:

1. **Rebuildable.** A derived index is built from the logs through the cursor and holds the store sequence it has reached. Deleting it loses nothing. Its layout carries a version, and a mismatch means delete and rebuild, never repair in place.
2. **Never on the write path.** The writer does not read, write or wait for any index. An index has one writing process of its own, under its own kernel lock.
3. **Never able to block the loop.** The loop starts an indexer detached and does not wait for it, and decides nothing from an index. A reader that needs the index shows how far behind it is: "index at 4,100 of 4,144".

**Size is shown.** Each index states an expected ceiling, and the view shows its size against it. Passing the ceiling is a reported defect. An index that grows unreported becomes a stall the moment the loop waits for it.

**The view's index** is SQLite, written by one indexer and opened read-only by everything else. During the migration it is today's file with today's tables, which is why the view's queries move last.

**There is no trace index.** Standing repository baseline from 2026-11-18 (no verbatim owner quote on file; documented in [`tools/tillr-trace/README.md`](../../tools/tillr-trace/README.md#no-index-every-answer-is-read-from-the-artifacts)): cached derived data is omitted until a measured performance problem asks for a cache. The loop runs no trace indexer, and `tillr-trace` and the view read a run's artifacts on demand. Any derived index that is added (such as the view's index under S4) is held to the three rules above, and reads the store through the cursor instead of opening the store's record files directly.

## 8. Alternatives inside the recommendation

| Alternative | Verdict |
| :--- | :--- |
| One log for the whole store, the same writer | Not chosen; the fallback. It allows a write across items and makes a machine crash trivially consistent, but a damaged line is everyone's and an item's history is scattered. It becomes the choice if trial 3 finds a cross-item write the model needs |
| The logs as the record and SQLite as an index the loop also reads | Rejected. It puts a derived file on the path that decides |
| A command writes for itself when no writer runs | Rejected. It is a second write path that runs only when the system is quiet, so it is never exercised under the conditions that break things |
| The loop is the writer | Rejected. Commands must work with the loop stopped, and a loop fault must not take the store with it |
| Flush in the background on a timer | Not needed. The kernel writes dirty pages back by itself, and the ruling accepts the window |

## 9. Migration, while the drain keeps running

### 9.1 What is fixed first, whatever is ruled

Each of these is a usage fault under the owner's standing rule that a lock failure gets a root cause and a fix, and none waits on anything in this document.

| Fault | Repair | Status on `HEAD` (`145af3e43e19`) |
| :--- | :--- | :--- |
| A landing holds the store's write lock while git moves the trunk ref | A short claim write, the git move with nothing held, and a short receipt write; a marker ref makes a repeat harmless | **Built:** `publishLanding`, `claimLanding` and `recordPublished` in `tools/tillr-land/land/landing.go`, pinned by `TestFinalMoveHoldsNoStoreWriteAndTheClaimRefusesClose` and `TestGitPreparationAllowsHeartbeatAndClose` |
| A process opens the store once per operation, so it repeats open/pragma work and manages dozens of `*sql.DB` pools | Share one reference-counted writable `*sql.DB` and read pool per canonical store path while held open (with `CheckpointOwner`'s dedicated keeper handle alongside [`store-checkpoint-restart.md`](../reference/store-checkpoint-restart.md)) | **Built (`52213689`, `t1`):** `tools/tillr/store` shares one reference-counted writable `*sql.DB` (plus sidecar) and read pool per canonical path, and `(*Loop).Run` in `tools/tillr-drain/drain/loop.go` holds a process-lifetime lease |
| A planning application discovers uncached Git/file inputs inside `WriteTx` | Pre-gather Git and file inputs in a read phase (`GatheringFor` + `writeGatheredFrom`), enforce `store.CheckIO` in `runhistory.Gather`, and run only state checks plus mutations inside `WriteTx` | **Built (`ba0854e6`, `t2`):** `applyPlanRecorded` in `tools/tillr-drain/drain/pass.go` pre-gathers inputs via `GatheringFor` + `writeGatheredFrom`, and `runhistory.Gather` in `tools/tillr-drain/internal/runhistory/gathered.go` enforces `store.CheckIO` (alongside `eventcache.go` + `narrowcache.go` in `97d6dc88`, `dd8ceaee`) |
| One event kind written far more often than anything reads it | Fixed where the event is written; no structure should absorb it | **Built (`c0aeaa95`):** `run.child-session` (which had accounted for 1,267,132 of 1,294,976 events in the store on 2026-11-19) now writes only on child start and completion in `tools/tillr-run/run/progress.go` (`progress_internal_test.go`) |

These are the same change the interface later makes structural, so none is thrown away.

### 9.2 The order, against the graph design's sixteen steps

[The graph design's migration order](./tillr-graph-is-the-path.md#13-migration-order) (now seventeen steps, with step 17 added after storage) puts "the policy function and the store's checks" at step 3 and the storage structure at step 16. If storage were one step at the end, the checks would be written into SQL transactions at step 3, steps 4 to 15 would each add SQL over graph tables, and step 16 would rewrite all of it. So storage is four stages, each one shippable and each a place to stop:

| Stage | What moves | Where it sits |
| :--- | :--- | :--- |
| **S1** | The faults of [Section 9.1](#91-what-is-fixed-first-whatever-is-ruled) | Now; beside step 1 |
| **S2** | The interface of [Section 6](#6-the-interface-the-rest-of-tillr-sees), with the fog checks as pure functions, implemented over today's SQLite file | It is step 3's "store's checks". Steps 4 to 15 write graph state only through it |
| **S3** | One writer: every graph write goes through one process. The record is still the SQLite file. This is structure B, complete | After step 3; independent of steps 4 to 15 |
| **S4** | The record becomes the logs, item by item; the SQLite file becomes the view's index | After S3, after the trials, and after [OQ-TS1](#OQ-TS1) |

**Step 3 is built over today's SQLite file, behind the interface.** This is the designer's decision, recorded in the ledger as [OQ-TS2](#OQ-TS2), and the owner may overturn it. Two reasons carry it. No step of the graph design then waits on a store that is still being trialed. And the SQLite implementation of the interface becomes the reference the logs are checked against. The checks are pure functions written once, so only a thin layer is replaced later. The alternative, holding step 3 until the new store exists, is rejected: it stops the whole graph migration behind trials that have not been run, to save replacing that one layer.

### 9.3 How existing state is carried over

- **Into S2:** as the graph design states, runs recorded before step 3 are imported as done nodes.
- **Into S4, one item at a time.** An item's graph lives in exactly one structure, and a line in the queue's record says which. An item with no claimed node is moved by writing its history to a new log in order and then that marker; a new item starts in a log. An item with a running node moves when the node ends. The drain never stops, and a kill during a move leaves a log with no marker, which is deleted and written again.
- **The comparison.** While both exist, a check folds each moved item's log and compares it with what the SQLite implementation holds for it. A difference is a defect that stops moves, not items.
- **Complete classification of today's 69 tables ([`D-TS10`](#D-TS10)).** Running `go -C tools/tillr-store run . init --store <tmp.db>` and querying `SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name;` on `cff6605765d3` (2026-11-28) enumerates **69** tables across `tools/tillr/store`, `tools/tillr-item`, `tools/tillr-run`, `tools/tillr-land`, `tools/tillr-drain` and `tools/tillr/watch` (`tillr-trace` also creates three ephemeral in-memory tables — `obs_events`, `runs_index`, `claim_checks` — that never touch `state.db`). Every one of the 69 tables falls cleanly into one of four classes, with zero tables needing cross-table SQLite transactions:

  | Class under S4 | Count | Tables (`69` total) |
  | :--- | ---: | :--- |
  | **1. Per-item log (`items/<item-id>.jsonl`)** — superseded by item creation, revision, graph transforms, node claims, running notes, artifacts, and endings | **26** | `items`, `item_criteria`, `item_edges`, `item_question_waits`, `item_question_overrides`, `item_requests`, `request_words`, `item_splits`, `item_split_gaps`, `split_calls`, `idea_intake`, `comment_batches`, `runs`, `node_runs`, `node_artifacts`, `node_reused`, `workflow_selections`, `retries`, `dispatches`, `candidates`, `landing_attempts`, `landings`, `comment_runs`, `comment_arrivals`, `comment_deliveries`, `comment_reply_states` |
  | **2. Queue and coordinator log (`queue.jsonl`)** — charter settings, queue order/edges, roadmap sync residue, loop sessions/ticks/passes, backend availability and quota windows, trunk proof and history rewrites | **25** | `meta`, `graph_revisions`, `item_sync_residue`, `design_without_item`, `read_only_runs`, `drain_sessions`, `drain_runtime_config`, `drain_generations`, `drain_ticks`, `drain_passes`, `drain_pass_spend`, `backend_outcomes`, `backend_windows`, `backend_quota`, `backend_quota_readings`, `quota_pauses`, `last_designers`, `trunk_history`, `trunk_rewrites`, `trunk_rewrite_unmatched`, `rolling_state`, `rolling_runs`, `rolling_coverage`, `heavy_failing_tests`, `gate_spans` |
  | **3. Sibling subsystem logs under the same writer (`watch.jsonl` and `intake.jsonl`)** — watch episodes, silences, baselines, mail/foreground delivery receipts, and Vantage comment-poller observation cursors ([`D-TS10`](#D-TS10)) | **10** | `watch.jsonl` (7): `alert_episodes`, `alert_item_links`, `watch_silences`, `watch_rule_overrides`, `watch_rule_baselines`, `mail_deliveries`, `foreground_delivery`; `intake.jsonl` (3): `comment_intake`, `comment_intake_documents`, `comment_confirmation` |
  | **4. Derived in memory or retired with SQLite** — replaced by the per-log event streams, rebuilt in the writer's memory, or aliased for legacy surfaces (`D-VO9`) | **8** | `events` (split across item, queue and watch logs), `schema_migrations` (retired with SQLite record), `landing_claims` (rebuilt in writer memory and pinned by Git landing refs), `decisions`, `seat_dispatches`, `seat_waiting_choices`, `comment_taken` (derived in memory from open/closed item logs), `lanes` (legacy CLI/view projection over claimed nodes) |

### 9.4 Companion implementation plan

Buildable task definitions live in [`tillr-storage-plan.md`](./tillr-storage-plan.md) rather than inline blocks ([`tillr-per-step-question-holds.md`](../reference/tillr-per-step-question-holds.md)):

| Plan task | Stage | Status / waits on questions | Summary |
| :--- | :--- | :--- | :--- |
| `t1` | **S1** | **Built (`52213689`)** | Share one reference-counted writable `*sql.DB` and read pool per canonical store path across operations |
| `t2` | **S1** | **Built (`ba0854e6`)** | Pre-gather `applyPlanRecorded` Git/file inputs in a read phase (`GatheringFor` + `writeGatheredFrom`) and enforce `store.CheckIO` in `runhistory.Gather` |
| `t3` | **S2** | **Built (`eda4a3df`); retired ([`D-TS11`](#D-TS11))** | Add `tools/tillr/graphstore` implementing [Section 6](#6-the-interface-the-rest-of-tillr-sees), pure fog-of-war refusal checks, `request_id` idempotency, SQLite adapter, and `Store` conformance tests ([`OQ-TS2`](#OQ-TS2); shadow projection landed in Steps 3–4 via `recordGraphEnding`, and remaining graph-driven dispatcher cutover stays in [graph Step 9](./tillr-graph-is-the-path.md#13-migration-order)) |
| `t4` | **Trials** | **Built (`984a6b76`, `60b476c4`)** | Add `tools/tillr-store/trials` and record Trials 1 to 6 of [Section 10](#10-trials-owed-before-building) in [`tillr-storage-trials.md`](../reference/tillr-storage-trials.md) on a verified healthy file system |
| `t5` | **S3** | Waits on [`OQ-TS1`](#OQ-TS1) | Run every `graphstore` write in one per-store writer process over a Unix socket and `flock` (waiting with no time limit when busy) |
| `t6` | **S4** | Waits on [`OQ-TS1`](#OQ-TS1) | Move records item by item to `items/<id>.jsonl`, `queue.jsonl`, `watch.jsonl` and `intake.jsonl`, turning `state.db` into the detached view index |
| `t7` | **S3/S4** | Waits on [`OQ-TS3`](#OQ-TS3) | Apply the owner's stuck-writer policy to writer clients and `tillr store` |

## 10. Trials owed before building

All six trials ran on 2026-11-30 from [`tools/tillr-store/trials`](../../tools/tillr-store/trials/) (`984a6b76`) on a verified healthy btrfs file system and are recorded in full in [`tillr-storage-trials.md`](../reference/tillr-storage-trials.md) (`CURRENT`, verified at `fe64192683ca`):

| # | Trial | What it settled | Measured outcome (`tillr-storage-trials.md`) |
| :--- | :--- | :--- | :--- |
| 1 | **Today's shape with its faults fixed, and the recommended structure, whole.** Interleaved burst, 20-way race, 50-round `SIGKILL` (×3), throwaway test stores, and 1×/10×/100× startup across A, B, and L on a verified healthy file system | Whether any change of structure is still warranted, and whether L behaves like its parts | **0 violations across A, B, and L** (`0` lock errors, `0` double claims, `0` lost writes). `A` met the stop-at-S2 condition; `B` was slowest everywhere; `L` was fastest and smallest (0.1 ms / 354 B test store vs A's 43.3 ms / 894 KB; 2.5 s vs 12.8 s race; 614.5 ms 100× startup) |
| 2 | **A writer that is stuck and not dead.** `SIGSTOP`, blocked `write`, and spin in check for B and L | The writer lock, and the facts [OQ-TS3](#OQ-TS3) is ruled on | **`0` second writers** across all 6 scenarios (`flock` held); `0` lost writes; 37–74 ms restart; direct `L` log reads answered while writer was stopped |
| 3 | **Cross-item acts.** All ten rows of [Section 4.2](#42-does-the-model-need-a-write-across-two-items) as single-log writes with kills between every pair | Whether the model needs a write across items, and so per-item logs vs one store log | **46/46 kill points converged, `0` counterexamples** on L and B (watch-state alert-ID check not exercised because watch state is outside `graphstore`) |
| 4 | **An out-of-process CLI cursor reader.** Separate Go command process polling JSON events since a cursor and reading item logs during the burst workload | That no second parser or direct database attachment is needed | **900/900 events in order, `0` duplicates, `0` revision mismatches** across A, B, and L (mean poll 31.4 ms on L direct read, 41.7 ms on B, 78.7 ms on A) |
| 5 | **A simulated machine crash.** Random tail cuts on 1–5 logs across 200 rounds with a changed simulated `boot_id` | The cut rule of [Section 5.5](#55-kills-and-a-machine-crash) | **200/200 recovered** to the exact prior consistent state at first missing sequence − 1; **200/200 refused** without cutting when `boot_id` was unchanged |
| 6 | **Cross-PID-namespace / bind-mount writer and client.** Writer and client in distinct `CLONE_NEWPID` namespaces over one directory | `flock` and Unix domain socket across namespaces when PIDs do not cross | **Passed (`CLONE_NEWPID` permitted):** 100/100 writes, `flock` excluded a second writer, client detected namespace mismatch and refused to signal pid 1 (real host-vs-container command documented, not yet run) |

The 69-table classification of [Section 9.3](#93-how-existing-state-is-carried-over) is complete (`0` unclassified tables at `cff6605765d3`).

## 11. What would change the recommendation

| Finding | Then |
| :--- | :--- |
| Trial 1 shows no lock failure and no stall in today's shape once the usage faults are fixed | Stop at S2: the interface, over today's file, with many processes |
| Trial 1 loses an acknowledged write, or the whole structure is materially slower to start or to write than B | Stop at S3: one writer over SQLite |
| Trial 3 finds an act that must change two items or neither | One log for the store in place of one per item; the rest unchanged |
| The table classification finds many records that are neither graph, fact nor derived, and that must change together with the graph | Stop at S3: transactions across tables are what SQLite is for |
| Durability must survive power loss | Every structure then flushes before it acknowledges, the writer batches flushes, and the ranking is made again from C-sync, B and D |
| The store must serve more than one machine | PostgreSQL |
| Trial 2 shows the writer lock cannot be made to exclude a second writer in some reachable case | No single-writer structure stands, B included; the question returns to C with ordered locks or to D |

**How Trials 1 to 6 landed against the table above:** Row 1 triggered (`A` had `0` lock errors and `0` lost writes in Trial 1), while Rows 2, 3, 4, and 7 did not trigger against `L` (`L` lost `0` writes, beat `B` on every workload except 100× startup at 614.5 ms vs 33.7 ms, had `0` Trial 3 counterexamples across 46 kill points, and excluded every second writer in Trial 2). That is why [`OQ-TS1`](#OQ-TS1) now asks the owner directly whether to honor Row 1 (stop at S2) or proceed to S4 for test-store cost, contention speed, and single-representation logs.

## 12. What this does not cover

- How leases, lanes and the scheduler behave beyond what the store must hold; that is the graph design's.
- The view's pages, beyond the rule that they read an index or the cursor.
- Per-file task slices and verification commands live in [`tillr-storage-plan.md`](./tillr-storage-plan.md).
- Retention. Nothing here deletes history.

## 13. Risks

| Risk | What is done about it |
| :--- | :--- |
| **tillr owns a storage layer**, and hand-built file stores fail at torn tails, ordering and recovery | The layer is one append per write with one writer. Trials 1, 2 and 5 exercised all three with `0` violations (`tillr-storage-trials.md`). Stopping at S2 avoids owning it |
| **The writer is a single point of liveness** | Reads of an item do not need it (confirmed in Trial 2); a dead writer is replaced by the next client; a stuck one is [OQ-TS3](#OQ-TS3) |
| **The case for a new structure collapses** once the usage faults are fixed | Trial 1 confirmed `0` lock errors in `A`, so S2 is a complete stopping point ([OQ-TS1](#OQ-TS1) Option A) |
| **The cross-item argument is wrong somewhere** | Trial 3 exercised 46 kill points across all ten acts with `0` counterexamples; single-log store remains the fallback if a counterexample appears |
| **Ad hoc SQL over the record is lost** | The index answers the same questions, and it says how far behind it is |
| **Two structures exist during S4** | An item is in exactly one; the comparison check runs throughout; moves stop on the first difference |
| **The interim SQLite implementation of the interface is thrown away** | It is kept as the reference the logs are tested against |

---

## Decision Ledger

The `D-TS` rows are the designer's decisions, made so that the proposal is complete. None of them is the owner's ruling; the owner may overturn any of them, and all await review. [OQ-TS2](#OQ-TS2) was asked as a question and is recorded here as a designer's decision, because evidence settles it.

| ID | Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-TS1"></a>`D-TS1` | **Designer's decision; the owner may overturn this.** The rest of tillr writes the store through a narrow interface in the graph design's words, with no call that takes a statement, a function or a transaction. **Rejected:** passing SQL through a daemon, which keeps caller work inside a write. | 2026-11-17 | [Section 6](#6-the-interface-the-rest-of-tillr-sees) | Partial (`eda4a3df` `graphstore`; shadow projection in Steps 3–4 via `recordGraphEnding`, graph-driven dispatcher cutover in Step 9) |
| <a id="D-TS2"></a>`D-TS2` | **Designer's decision; the owner may overturn this.** The writer is whichever process holds a kernel lock; clients start one on demand; tests run it in-process; it exits when idle. **Rejected:** a command writing for itself when no writer runs, and the loop as the writer. | 2026-11-17 | [Section 5.6](#56-the-writers-life) | — (trialed in `984a6b76`) |
| <a id="D-TS3"></a>`D-TS3` | **Designer's decision; the owner may overturn this.** The write path never calls a flush, and the durability requirement is a process kill. **Rejected:** a flush per acknowledgement, which makes every write wait on the file system for a power-loss guarantee outside the standing baseline. | 2026-11-17 | [Section 2.1](#21-standing-constraints-and-owner-rulings) | — (trialed in `984a6b76`) |
| <a id="D-TS4"></a>`D-TS4` | **Designer's decision; the owner may overturn this.** No write spans two logs. Cross-item checks are reads of the writer's memory; cross-item effects are an ending followed by an idempotent rule or sync step across all ten acts of [Section 4.2](#42-does-the-model-need-a-write-across-two-items). **Rejected for now:** one log for the whole store, which stays the fallback if Trial 3 finds a counterexample. | 2026-11-17, updated 2026-11-28 | [Section 4.2](#42-does-the-model-need-a-write-across-two-items) | — (46/46 kill points converged in `984a6b76`) |
| <a id="D-TS5"></a>`D-TS5` | **Designer's decision; the owner may overturn this.** Liveness is a kernel lock the runner holds, not a stored row. **Rejected:** a heartbeat record, which is a frequent write in today's store and carries nothing anyone reads later. | 2026-11-17 | [Section 5.2](#52-the-record) | — |
| <a id="D-TS6"></a>`D-TS6` | **Designer's decision; the owner may overturn this.** Derived data is rebuildable, off the write path, and never waited on by the loop; each index shows its size against a ceiling and how far behind it is. **Rejected:** the loop reading an index to decide. | 2026-11-17 | [Section 7](#7-derived-data) | — |
| <a id="D-TS7"></a>`D-TS7` | **Designer's decision; the owner may overturn this.** After a machine crash the writer cuts the store back to the first gap in the store sequence by itself and reports what it set aside. **Rejected:** stopping for a person, which the no-hand-repair rule excludes. | 2026-11-17 | [Section 5.5](#55-kills-and-a-machine-crash) | — (200/200 rounds in `984a6b76`) |
| <a id="D-TS8"></a>`D-TS8` | **Designer's decision; the owner may overturn this.** Storage is staged across the graph design's steps: usage faults (`t1`, `t2`), the narrow `graphstore` package and pure fog checks (`t3`) plus the repository trial harness (`t4`), one writer over SQLite (`t5`), then logs item by item (`t6`). **Rejected:** building the new store beside the drain and switching over. | 2026-11-17, updated 2026-12-03 | [Section 9.2](#92-the-order-against-the-graph-designs-sixteen-steps), [Section 9.4](#94-companion-implementation-plan) | Partial (`t1`–`t4` built: `52213689`, `ba0854e6`, `eda4a3df`, `984a6b76`) |
| <a id="D-TS9"></a>`D-TS9` | **Designer's decision; the owner may overturn this.** PostgreSQL, the other servers and the other embedded engines are rejected, with the reasons of the verdict table. | 2026-11-17 | [Section 4.3](#43-the-verdicts) | — |
| <a id="D-TS10"></a>`D-TS10` | **Designer's decision; the owner may overturn this.** Under S4, the 10 non-graph operational tables in `state.db` (`alert_episodes`, `alert_item_links`, `watch_silences`, `watch_rule_overrides`, `watch_rule_baselines`, `mail_deliveries`, `foreground_delivery`, and `comment_intake`, `comment_intake_documents`, `comment_confirmation`) live in two small sibling logs (`watch.jsonl` and `intake.jsonl`) under the same single writer process and store sequence rather than keeping `state.db` writable beside the item logs; `tillr item request --alert` checks `alert_episodes` in the writer's memory before appending `Create an item` (carrying `linked_alerts`) and the `watch.jsonl` link record. **Rejected:** leaving a writable SQLite file for watch/comment-intake while graph items move to logs, which keeps two primary storage engines and SQLite's writer lock alive; and folding watch silences or poller timestamps into `queue.jsonl`, which pollutes the policy function's queue log with non-graph operational noise. | 2026-11-28 | [Section 9.3](#93-how-existing-state-is-carried-over) | — |
| <a id="D-TS11"></a>`D-TS11` | **Designer's decision; the owner may overturn this.** Retire companion-plan task `t3` (`item-tillr-storage-t3`) from active dispatch in [`tillr-storage-plan.md`](./tillr-storage-plan.md#task-t3-add-toolstillrgraphstore-with-the-narrow-section-6-interface-pure-fog-checks-and-sqlite-implementation) via `- **Cancelled by ruling:**` because all three criteria (`c1`–`c3`) for `tools/tillr/graphstore` (the narrow [Section 6](#6-the-interface-the-rest-of-tillr-sees) `Store` interface, pure fog-of-war refusal checks, SQLite backend, exported conformance suite, and pack mirror) already landed on trunk in `eda4a3df`, answering `conflict-run-item-tillr-storage-t3-a1-n1` without dispatching a no-op build. Steps 3–4 already landed the shadow projection (`recordGraphEnding` in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) writes through `graphwire.Writer` while retaining the legacy `node_endings` write), and the remaining graph-driven fog-node dispatcher cutover belongs to Step 9 of [`tillr-graph-is-the-path.md` §13](./tillr-graph-is-the-path.md#13-migration-order). **Rejected:** leaving `t3` uncancelled in `## Tasks`, which re-queues a no-op build whenever the store syncs fresh, or deleting the `### Task t3` heading, which drops the task's identity from the plan. | 2026-12-20 | [Section 9.4](#94-companion-implementation-plan) | Built (`eda4a3df`) |
| `OQ-TS2` | **Designer's decision; the owner may overturn this.** The graph design's third step builds its store checks on today's SQLite file, behind the new interface (`t3` in [`tillr-storage-plan.md`](./tillr-storage-plan.md)). **Evidence:** the interface is what stops a caller from doing other work under the lock, and it is needed whatever the structure; the checks are pure functions written once, so only a thin layer is replaced if the structure changes; and no graph step then waits on trials. **Rejected:** waiting for the new store, whose only effect is to delay every later step of the graph design. | 2026-11-18 | [Section 9.2](#92-the-order-against-the-graph-designs-sixteen-steps) | Built (`eda4a3df`) |

---

## Open Questions

1. 💬 **OQ-TS1: With all four usage faults fixed and Trials 1 to 6 measured, should tillr stop at S2 (SQLite behind `graphstore`) or build S4 (single writer over per-item logs)?**

   <!-- vantage: question id=OQ-TS1 leaning="Stop at S2 (Option A) unless throwaway test-store speed and single-representation logs justify owning a custom storage layer: Trial 1 recorded zero lock errors and zero lost writes in A under load 100/57/39, meeting Section 11's stop condition, while graphstore (t3) keeps S4 cheap to revisit later." -->

   _Leaning:_ Stop at S2 (Option A) unless throwaway test-store speed and single-representation logs justify owning a custom storage layer: Trial 1 recorded zero lock errors and zero lost writes in A under load 100/57/39, meeting [Section 11](#11-what-would-change-the-recommendation)'s stop condition, while `graphstore` (`t3`) keeps S4 cheap to revisit later.

   All four S1 usage faults (`publishLanding`, `c0aeaa95`, `52213689`, `ba0854e6`) and `tools/tillr/graphstore` (`eda4a3df`) are built, and Trials 1 to 6 ran on a verified healthy btrfs file system ([`tillr-storage-trials.md`](../reference/tillr-storage-trials.md), `CURRENT`, verified `fe64192683ca`):

   - **Option A — Stop at S2 (keep multi-process SQLite behind `graphstore`, retire S3/S4 and withdraw [OQ-TS3](#OQ-TS3)).** Trial 1 recorded `0` lock errors, `0` double claims, and `0` lost writes in `A` across 3,600 burst writes, 3,000 20-way claims, and 150 `SIGKILL` rounds under load 100/57/39. Tillr avoids owning a custom storage layer, a writer daemon lifecycle, and a 69-table migration, while `graphstore` (`t3`) already gives Step 3 of the graph design its narrow interface and pure fog checks.
   - **Option B — Proceed to S4 (single writer over per-item logs `items/<id>.jsonl` + `queue.jsonl` + `watch.jsonl` + `intake.jsonl`, SQLite as detached view index; unblocks [OQ-TS3](#OQ-TS3)).** `L` passed all six trials with `0` violations (`0` Trial 3 cross-item counterexamples across 46 kill points, `200/200` Trial 5 crash recoveries, clean Trial 6 cross-namespace exclusion) and beat `A` on throwaway test stores (**0.1 ms / 354 B** vs **43.3 ms / 894 KB**), 20-way contention (**2.5 s** vs **12.8 s**), burst writes (**2.1 s** vs **3.9 s**), and 100× disk size (**15.8 MiB** vs B's **3.35 GiB**), at the cost of owning the log layer, the writer daemon, a 614.5 ms 100× cold start, and migrating existing tables. (Structure `B` / S3 was slower than both `A` and `L` in every Trial 1 workload and is not recommended as a stopping point on its own.)

   **Answer:**
   > _(empty — fill in when decided)_

2. 🔒 **OQ-TS3: When the store's writer process stops answering, may a command kill it?**

   <!-- vantage: question id=OQ-TS3 blocked-on="./tillr-storage.md#OQ-TS1" -->

   [Trial 2](../reference/tillr-storage-trials.md#trial-2-a-writer-that-is-stuck-and-not-dead) and [Trial 6](../reference/tillr-storage-trials.md#trial-6-across-pid-namespaces) are now measured: `flock` excluded a second writer in all six stuck scenarios (`SIGSTOP`, blocked `write`, in-check spin), restart to first write took 37–74 ms, direct reads of `L` logs succeeded while the writer was stopped, and a client in another PID namespace detected the mismatch and refused to signal pid 1. This question now waits solely on [OQ-TS1](#OQ-TS1): if Option A (stop at S2) is chosen, this question is withdrawn; if Option B (S4) is chosen, this question opens for ruling while the standing rule (wait with no time limit and report the writer's pid and state) holds.

   **Answer:**
   > _(empty — fill in when decided)_
