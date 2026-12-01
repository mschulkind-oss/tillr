---
title: "Storage trials — Trials 1 to 6 of the repository storage design, as measured"
status: accepted
stage: CURRENT
verified: 2026-12-01
verified_commit: fe64192683ca8fcdad4d39e94b571dc41c96d9f2
tags: [tillr, store, storage, trials, reference]
covers:
  - tools/tillr-store/trials/
  - tools/tillr-store/trialsface.go
summary: "What `tillr store trials` measured on 2026-11-30 for three storage structures behind graphstore: many processes over one SQLite file (A), one writer over SQLite (B) and one writer over a log per item (L). Correctness counts are zero lost acknowledged writes, zero double claims and zero counterexamples; every time is a measurement and none is judged."
---

# Storage trials — Trials 1 to 6 of the repository storage design, as measured

**Status:** Verified 2026-12-01 against `fe64192683ca8fcdad4d39e94b571dc41c96d9f2` by reading the code named in `covers`. Measurements below are from the 2026-11-30 run recorded in commit `984a6b76`.

This page records one run of the harness in [`tools/tillr-store/trials`](../../tools/tillr-store/trials/),
the command [`tillr store trials`](../../tools/tillr-store/README.md#storage-trials). The trials are
those listed in [Section 10 of the storage design](../design/tillr-storage.md#10-trials-owed-before-building).
This page states what was measured and nothing about what to build.

| Component | Lives in |
| :--- | :--- |
| `tillr store trials` CLI face | [`tools/tillr-store/trialsface.go`](../../tools/tillr-store/trialsface.go) (`trialsFace`) |
| Trial harness, structures **A**, **B**, **L**, and report | [`tools/tillr-store/trials`](../../tools/tillr-store/trials/) (`Run`, `CheckFS`, `Results.Markdown`) |
| Conformance suite for **A**, **B**, and **L** | [`structures_test.go`](../../tools/tillr-store/trials/structures_test.go) |

**Reading the numbers.** A correctness count is an invariant of the run: the run exits nonzero if it breaks.
An elapsed time is a measurement only; no check in the harness compares one to a limit. Each time is the
median of three interleaved rounds with the fastest and slowest beside it in brackets. **Interleaved** means
every structure runs each workload in each round, and the order rotates between rounds so each structure
takes each position.

## What was run

Date: 2026-11-30. Commit: `984a6b76` (verified at `fe64192683ca8fcdad4d39e94b571dc41c96d9f2`), built with `go build` of `tools/tillr-store`.

```bash
cd tools/tillr-store && go build -o tillr-store-trials .
./tillr-store-trials trials --dir <directory on the file system under test> --results results.json --report tables.md
go -C tools/tillr-store test ./trials
```

The `trials` command ran with its defaults, which are `--rounds 3 --procs 4 --burst-items 60 --claimers 20
--race-items 100 --kill-rounds 50 --test-stores 30 --unit 100 --volumes 1,10,100 --cut-rounds 200`. It exited
0, which means the file system passed before and after, and no invariant broke. The tables below are the
`--report` output, with the run's directory names removed.

**The host was busy.** The 1-minute, 5-minute and 15-minute load averages read 100, 57 and 39 while the run
was in flight, because other lanes shared the machine. Every time below includes that contention. The same
contention hit all three structures, which is what interleaving is for, and the spread beside each median shows
how much it moved.

### The structures

| Name | What it is |
| :--- | :--- |
| **A** | Each process opens the SQLite `graphstore` file itself, through `tools/tillr/store` as it stands in the tree. |
| **B** | One writer process over the same SQLite `graphstore`. Clients reach it through a Unix domain socket. The writer is whichever process holds a kernel `flock` on `writer.lock`. |
| **L** | One writer process over `items/<id>.jsonl` and `queue.jsonl`. One `write` call appends one line. No flush is called anywhere on the write path. At start the writer cuts a torn last line, and when the boot id changed it moves every line above the first missing store sequence number into `side/`. |

A client of B or L that finds no writer starts one detached and waits for it with no time limit. A call is sent
again with its same request id after a connection fails. All three pass the `graphstore` conformance suite
(`TestAConformance`, `TestLConformance` and `TestBAndLConformanceThroughTheSocket` in
[`structures_test.go`](../../tools/tillr-store/trials/structures_test.go)).

### The file system check

`tillr store trials` checks the directory's file system before the first trial and after the last, and
refuses to record when either check fails or a writer log shows an I/O error: exit 1 and no output. Both checks
passed.

| Check | Before | After |
| :--- | :--- | :--- |
| File system and mount | btrfs, `rw,relatime`, 856,391 MiB free | same |
| Free space of at least 512 MiB | pass | pass |
| Write, sync, read back and compare 8 MiB by sha256 | pass | pass |
| Eight concurrent `O_APPEND` writers leave whole lines | pass | pass |
| `flock` excludes a second holder | pass | pass |
| A Unix socket binds and connects | pass | pass |
| The kernel log shows no I/O error | pass | pass |

## Trial 1: today's shape, the single writers, and the log

### Burst workload

Four worker processes each file 60 items (create, plan four nodes, claim, note, end, then three reads), so a
run is 1,200 writes. Counts are summed over the three rounds.

| Structure | Wall ms | Lock errors | Other errors | Acknowledged writes | Lost | Applied twice |
| :--- | :--- | ---: | ---: | ---: | ---: | ---: |
| A | 3934 (3931 to 11708) | 0 | 0 | 3600 | 0 | 0 |
| B | 10548 (9017 to 15856) | 0 | 0 | 3600 | 0 | 0 |
| L | 2138 (1579 to 2165) | 0 | 0 | 3600 | 0 | 0 |

### 20-way claim race

Twenty processes claim 1,000 nodes (100 items of ten nodes each). Each loop lists ready nodes, picks one and
claims it at the revision it read. A refused claim reads again. "Claimed" sums the three rounds, so 3,000
is 1,000 in each.

| Structure | Claimed | Double claims | Unclaimed | Lock errors | Wall ms |
| :--- | ---: | ---: | ---: | ---: | :--- |
| A | 3000 | 0 | 0 | 0 | 12834 (10592 to 14124) |
| B | 3000 | 0 | 0 | 0 | 38526 (27505 to 42882) |
| L | 3000 | 0 | 0 | 0 | 2495 (1947 to 3168) |

### Random SIGKILL recovery

Fifty rounds in each of the three rounds. A round starts a workload process and kills a victim at a random
moment: the workload process for A, which holds the database, and the writer for B and L, while the client
keeps sending and sends again after a failed connection. The store is then opened again and every
acknowledged request id must be one applied event, with no gap in the store sequence.

| Structure | Victims killed | Acknowledged writes | Lost | Applied twice | Rounds with a gap | Torn tails cut | Open errors |
| :--- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| A | 150 | 2358 | 0 | 0 | 0 | 0 | 0 |
| B | 150 | 725 | 0 | 0 | 0 | 0 | 0 |
| L | 150 | 1814 | 0 | 0 | 0 | 0 | 0 |

No kill of the L writer left a torn line in 150 kills. Torn tails are the case Trial 5 forces by cutting files.

### Throwaway test stores

Thirty stores per structure per round: open, file one item, close. In a test, B and L run the writer's code
inside the test process with `writer.lock` held and no socket, so B's row is A's plus the lock.

| Structure | Median ms | Slowest ms | Bytes on disk | Files |
| :--- | :--- | :--- | ---: | ---: |
| A | 43.3 (40.9 to 58.4) | 188.8 | 893,856 | 4 |
| B | 67.5 (37.7 to 196.9) | 538.1 | 893,882 | 5 |
| L | 0.1 (0.1 to 0.3) | 16.0 | 354 | 3 |

### Writer startup against volume

One unit ("1x") is 100 items of five writes each, a size this harness chose and this page coins; 10x and 100x
are 10 and 100 times that. The time runs from starting the writer process to its first answer; the writer is
killed with `SIGKILL` between rounds so no clean shutdown is involved. "Store open" is the part inside the
process that reads the store. The store bytes include every file in the directory.

| Structure | Volume | Items | Events | Store bytes | Files | Start to first answer ms | Store open ms |
| :--- | ---: | ---: | ---: | ---: | ---: | :--- | :--- |
| B | 1x | 100 | 500 | 17,136,597 | 6 | 30.5 (29.4 to 31.4) | 7.3 |
| L | 1x | 100 | 500 | 152,214 | 103 | 37.0 (33.9 to 38.6) | 9.9 |
| B | 10x | 1,000 | 5,000 | 182,924,574 | 6 | 35.8 (34.0 to 47.3) | 7.8 |
| L | 10x | 1,000 | 5,000 | 1,552,520 | 1,003 | 96.1 (95.7 to 112.5) | 71.4 |
| B | 100x | 10,000 | 50,000 | 3,354,940,871 | 6 | 33.7 (29.9 to 40.7) | 6.3 |
| L | 100x | 10,000 | 50,000 | 15,843,526 | 10,003 | 614.5 (607.2 to 619.4) | 589.0 |

Populating the stores in process took, once each: B 270 ms, 3,187 ms and 99,048 ms; L 36 ms, 455 ms and 1,437 ms.
B's directory holds a full snapshot of the item graph at every revision (`gs_revisions`) and SQLite's write-ahead log.

## Trial 2: a writer that is stuck and not dead

For each way of sticking the writer the harness records what a client sees, whether a second writer can run
beside it, and the cost of a restart. In every scenario the second writer was started and exited at once
(20 to 37 ms) with `writer.lock` still held by the first, so **no second writer ran in any of six
scenarios**. No scenario lost an acknowledged write.

| Scenario | How it was made | Writer state | CPU in 500 ms | A write | A read | Restart to first write |
| :--- | :--- | :--- | ---: | :--- | :--- | ---: |
| B, `SIGSTOP` | `SIGSTOP` to the writer's pid | `T` | 0 ms | no answer in 1.5 s | no answer in 1 s | 70 ms |
| B, blocked write | Simulated: the writer parks inside its write critical section, because SQLite has no `write` call to block | `S` | 0 ms | no answer in 1.5 s | answered | 71 ms |
| B, spin in check | A request whose check spins, inside the write critical section | `S` | 470 ms | no answer in 1.5 s | answered | 74 ms |
| L, `SIGSTOP` | `SIGSTOP` to the writer's pid | `T` | 0 ms | no answer in 1.5 s | no answer in 1 s | 37 ms |
| L, blocked write | Real: the item's log is a FIFO nobody reads, so `write(2)` blocks once the 64 KiB pipe is full | `S` | 0 ms | no answer in 1.5 s | no answer in 1 s | 66 ms |
| L, spin in check | A request whose check spins, inside the write critical section | `R` | 460 ms | no answer in 1.5 s | answered | 37 ms |

What a waiting client reports after half a second is one line naming the writer, for example "the writer of
`<dir>` (L, pid 315329, process state T) has not answered". The client has no time limit; the harness
canceled each call at its own deadline.

Other observations:

- **A stopped L writer's logs stay readable.** The direct reader returned all 5 acknowledged events with no
  writer, for `SIGSTOP`, blocked write and spin alike.
- **A request a client gave up on can still apply.** After `SIGCONT` the L writer applied the write the client
  had abandoned while the writer was stopped. The B writer did not apply the one it was sent.
- **After a stop, a read answered in 4 ms (B) and 5 ms (L).**

## Trial 3: acts that touch two items, or an item and the queue

Each act of the table in [Section 4.2 of the design](../design/tillr-storage.md#42-does-the-model-need-a-write-across-two-items)
is written as single-log writes with fixed request ids. For each point after write *k* the harness runs the
first *k* writes, kills the writer with `SIGKILL`, evaluates the whole act again, and compares a hash of the
whole store (queue, every item at its latest revision, the event log) with the store an uninterrupted run left.
Single-write acts are killed after their one write. It ran on L and on B.

| Act | Writes | Kill points per structure | Converged on L | Converged on B | The store held after write 1 and a kill |
| :--- | ---: | ---: | ---: | ---: | :--- |
| Landing | 2 | 2 | 2 | 2 | a claimed node with no ending |
| Close against land | 1 | 1 | 1 | 1 | the revision |
| Running-agent limit and checkout ownership | 1 | 1 | 1 | 1 | the claim |
| Filing an item with an `after` prerequisite | 2 | 2 | 2 | 2 | the item, with no queue edge |
| Splitting an item into parts | 4 | 4 | 4 | 4 | the first child, with the parent still open |
| An inter-item edge or queue-plan proposal | 2 | 2 | 2 | 2 | the ended planner node, with no edge |
| Proof failure to a mechanic item | 3 | 3 | 3 | 3 | the proof fact, with no fixer item |
| Early design landing and companion sync | 4 | 4 | 4 | 4 | the ended design node, with no companions |
| Hoisting a dispatched child subagent | 2 | 2 | 2 | 2 | the child item, with no note on the parent |
| Filing a request linked to a watch alert | 2 | 2 | 2 | 2 | the item, with no link fact |

**46 kill points, 0 counterexamples.** Not exercised: the design's check that an alert id exists in the watch
episodes before step 1, because the watch state is not part of `graphstore`.

## Trial 4: out-of-process Go readers

A separate command process (a new process each poll) reads JSON events since a cursor, and reads one item,
while three workers run the burst workload (900 writes). For L the reader opens the log files directly with
no writer and no lock, and takes complete lines only. When a later line shows in one log before an earlier
one in another, it stops at the first missing sequence number and the next poll continues.

| Structure | Reader | Reader processes | Events delivered | Duplicates | Out of order | Reads that stopped at a gap | Missing at end | Item reads | Revisions that differed | Mean process ms |
| :--- | :--- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| A | opens the SQLite file in its own process | 9 | 900 | 0 | 0 | 0 | 0 | 182 | 0 | 78.7 |
| B | asks the writer over the socket | 44 | 900 | 0 | 0 | 0 | 0 | 191 | 0 | 41.7 |
| L | reads the log files directly | 17 | 900 | 0 | 0 | 1 | 0 | 184 | 0 | 31.4 |

Every poll was a Go process; no second parser and no direct database attachment was used.

## Trial 5: a simulated machine crash

The store is 134 writes in 25 logs. Each of 200 rounds copies it, cuts a random number of bytes off the tails of
one to five random logs (some cuts land inside a line), and starts the log store with a changed simulated boot
id. The expected head is computed apart from the store: the first missing sequence number among complete
lines, minus one. The recovered store must equal a store built fresh from only the first *head* writes.

| Count | Value |
| :--- | ---: |
| Rounds | 200 |
| Recovered to a state the store once held | 200 |
| Did not | 0 |
| Head equal to the first missing number minus one | 200 |
| Rounds whose cuts left a sequence gap | 200 |
| Of those, refused without cutting when the boot id was unchanged | 200 |
| Lines moved to side files, in total | 18,134 |
| Torn tails cut, in total | 585 |
| Most writes lost in one round | 134 |
| Second start on the same boot changed nothing | 200 |
| The next write took the next sequence number | 200 |

## Trial 6: across PID namespaces

`CLONE_NEWPID` was permitted in the run's environment, so the namespace test ran. The writer ran in a new PID
namespace (`pid:[4026532833]`) and the client in its parent's (`pid:[4026532835]`), over one directory.

- The writer wrote its own view of its pid, 1, into `writer.lock`; the parent knows it as another pid.
- The client made 100 writes through the socket; 0 were lost.
- A second writer started in the client's namespace did not run: `flock` excluded it.
- The client recognized the namespace mismatch and refused to signal pid 1. What it reported: "the writer of
  `<dir>` (L, pid 1 in pid:[4026532833]) lives in another PID namespace: its pid cannot be signaled from here, so
  this client can only wait".
- After the harness killed the writer by its parent-side pid, the next client call started a replacement in its
  own namespace and succeeded.

**When it cannot unshare.** Where neither `CLONE_NEWPID` nor `CLONE_NEWUSER|CLONE_NEWPID` is permitted, the
harness records `unshare: skipped` with the kernel's reason and runs nothing else of Trial 6. It does not fail.

**On a real host and container.** Run the writer on one side and the client on the other over one shared
directory:

```bash
# Host side: a writer in the host's PID namespace, in the foreground, until idle for 20 s
tillr store trials --trial 6 --role writer --dir /shared/store-trial

# Container side: a client in its own PID namespace over the same directory
podman run --rm -v /shared/store-trial:/shared/store-trial <image with tillr> \
  tillr store trials --trial 6 --role client --dir /shared/store-trial
```

The client prints one JSON line: both PID namespaces, the pid written in `writer.lock`, the writes
acknowledged and found again, and what it says it is waiting on. This run did not use a real container.

## Violations

None. Zero double claims, zero lost acknowledged writes, zero writes applied twice, zero sequence gaps after a
kill, zero second writers, and zero counterexamples in Trial 3 across the run.
