---
title: "Test a charter that compares two runs"
status: accepted
stage: CURRENT
tags: [tillr, guide, charters, testing]
summary: "Adapt the pair-check CLI tests to check evidence, costs and recovery when a charter publishes a result outside tillr."
---

# Test a charter that compares two runs

Two commands can exit successfully and still give you the wrong comparison. Test your
[charter](./charters.md) against inputs you control, then interrupt publication and check
what a second invocation does to the first result.

## Run the example

Use a **Linux host or Linux VM** with the Go toolchain installed. Each end-to-end scenario
runs `tillr drain loop`, which requires Linux to establish process ownership for recovery.
This requirement applies even to `loop --check`. From the tillr repository root, run:

```sh
(cd tools/tillr && go test ./scenario -run '^TestPairCheck' -count=1 -v)
```

The [test harness](../../tools/tillr/scenario/pair_check_test.go) runs the real CLI in a
fresh project without a Git repository or a model. It builds a small external program,
registers it as both commands and the `complete-item` hook, and installs the
[charter](../../tools/tillr/scenario/testdata/pair-check/charter.json) and
[workflow](../../tools/tillr/scenario/testdata/pair-check/pair@v1.json). The workflow runs
`left` and then `right`. Each side (an **arm**) adds two integers and normally writes a
**receipt**, a record of its inputs, result, run identity and synthetic cost.

Look for `TestPairCheckNonGit`, `TestPairCheckInputPolicy`, `TestPairCheckPartialPublication`
and `TestPairCheckPublicationCrash`. Both publication tests need a filesystem that supports
hard links. The crash test also uses `/proc` and abstract Unix sockets. The same command
runs `TestPairCheckReapEvidence`, a separate check of the recovery explanation.

## Build an independent check

Use `newPairProject` as a recipe, not a CLI that accepts arbitrary charters. Replace the
commands, hook, workflow, criteria and expected results with your own. Keep the test driver
separate from the hook: if both call the same receipt selector, both can accept the same
wrong run.

1. **Start with known inputs.** In a disposable root, run `tillr watch lint`, `tillr store init`
   with `--charter` (`--definition` is an alias), `tillr item apply` and `tillr drain loop --check`. Run the loop without
   `--check` with one lane and `--exit-when-drained`. Save the inputs independently of the
   commands so that you can recompute each expected result.
2. **Reconstruct the attempt.** Export `tillr store events --store "$db" --since 0 --output events.json`.
   The hook receives the final `--run`. Find its `run.allocate` for this item and read the
   `attempt` number. For this workflow require exactly one left and one right allocation in
   that attempt, in order, with distinct run IDs and the supplied run last. Match each to
   `run.finish` by run ID and node. The [hook](../../tools/tillr/scenario/testdata/pair-check/main.go)
   checks `tillr run status` for successful command exits. Never fill a gap with a receipt
   from a previous attempt.
3. **Check the files yourself.** The commands write to `TILLR_OUTPUTS_DIR`, here
   `.tillr/loop/<run>/artifacts`. Compare `execution.json` and any `receipt.json` with the
   expected item, node, run, operands, sum and units. For file inputs, hash the original
   bytes and check the actual operands too. Inspect any `redelivery.json` separately.
4. **Check what the reader sees.** For a finished pair, require one `item.verdict` then one
   `item.update` after both finishes. Compare the criterion, state and `lifecycle_by` with
   `tillr item show`. Follow the verdict's `evidence` and the item's `resolves_via` to the
   same file. Check its contents against the runs you selected independently. For a hold,
   inspect `tillr drain why` and check that no premature verdict or state change occurred.

## Failure matrix

For ordinary completions, inspect `.tillr/<item>/decision.json` for the accepted receipts.
Only `compared` (`done`) gets a `comparison.json` with the selected pair. The charter also
finishes `inconclusive` (`not-done`); that result does not require a retry.

| Fixture item | What to inject | What to check |
| --- | --- | --- |
| `pair-full` | 1 + 4 and 2 + 3 | Both receipts match the inputs. Publish one comparison. |
| `pair-missing` | Right exits zero without a receipt | Two executions, only left accepted, `inconclusive`. |
| `pair-duplicate` | Deliver the same right receipt twice | Count one duplicate, select right once, finish `compared`. |
| `pair-conflict` | Change right's units from 5 to 41 on redelivery | Keep both original receipts, report `Conflicting receipt`, finish `inconclusive`. |
| `pair-disagree` | Valid sums of 17 and 18 | Accept both receipts, report `Sums differ`, finish `inconclusive`. |
| `pair-wrong-input` | Use 10 + 7 instead of 11 + 6 with the expected input digest | Even though both sums are 17, reject right and finish `inconclusive`. |
| `pair-retry` | Left writes a plausible receipt and exits 17 | Hold `queued` with `command-fault`. No right run until authorized retry. |
| `pair-publish` | Stop the drain after publication, before the hook replies | Restart and replay completion on the same runs. Finish `compared`. |
| `pair-partial` | Hook publishes a report and exits 73 while the drain lives | Hold `queued` with `complete-item-fault`. Clear the fault, run both arms again and finish `inconclusive`. |

## Count executions separately from selected results

For `pair-retry`, authorize the retry with `tillr drain retry` naming the failed `--run`,
`--item`, `--by` and `--why`. Check `supersedes_run_id`. Repair the synthetic command
before restarting the loop. Both new runs belong to attempt 2. Preserve the failed run's
history and receipt, but exclude it from the comparison.

Count **attempted** units once per execution, including failed commands and commands with
missing receipts. A second delivery adds no execution. Count **selected** units from the
published pair. The retry costs 13 + 7 + 5 = **25 attempted** and 7 + 5 = **12 selected**.
These units belong to the fixture. Core records `spend_status: not-applicable` and no
`usage.cost_usd` for these commands. Use your own accounting source for actual charges.

## Distinguish replay from clearing a fault

Core records runs and attempts, manages holds and claims on completion work, and applies
valid hook responses. Your hook judges the evidence. The **sink**, the destination that
stores the published result, must cooperate if repeated calls should leave one result.

- **Replay after the drain dies.** The [Linux test](../../tools/tillr/scenario/pair_publication_linux_test.go)
  pauses the hook after it creates `comparison.json`, before the decision or verdict.
  On ordinary restart, check for `drain.examination-released` with cause `reap`, then
  `drain.examination-claimed` for the same right run. Require no new allocations, retry
  authorization or fault clearance. Verify that the hook matched the existing comparison
  and that both the file identity and bytes stayed the same.
- **Clear only the recorded fault after the hook exits.** In `TestPairCheckPartialPublication`,
  `report.md` exists without a manifest or verdict. Inspect the fault and the report first.
  Use `tillr drain clear-fault --store "$db" --item pair-partial --fault "$seq" --json` with
  the `drain.item-fault` event sequence. Check the cleared run and fault. Clearing permits
  new work; it does not replay the old hook. On the next loop require four distinct run IDs
  across two attempts. The report identifies the item, workflow version and input hash, so
  it stays unchanged. Verify that `evidence-manifest.json` binds its hash to **both new runs**,
  the new left receipt hash, the missing right receipt and the `not-done` verdict for `c1`.

In these two cases `linkOrMatch` creates a file by hard link, accepts identical existing
bytes and refuses to replace different bytes. Test the equivalent rule at your own sink
with a stable key and an independent readback. Core does **not** guarantee exactly-once
external effects. A reader can see a report before its manifest, and these process tests
do not establish durability after power loss.
