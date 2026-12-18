# Yardstick v1: did changing the brief help?

Compare decisions for one fixed task with the original brief (baseline) and a changed
brief (treatment). This kit contains data, not a runner. To check your implementation,
read each case and compare your JSON output with its result, ignoring object key order.
All examples are invented. None measures a model or represents actual spending.

| Case | Expected result | What to check |
| --- | --- | --- |
| [Savings](examples/savings.case.json) | [Compared](examples/savings.result.json) | Same correct decision, 40 fewer tokens |
| [Regression](examples/regression.case.json) | [Compared](examples/regression.result.json) | Guess instead of deferring, despite fewer searches |
| [Incomplete](examples/incomplete.case.json) | [Incomplete](examples/incomplete.result.json) | Replaying the baseline cannot supply the treatment |
| [Retry](examples/retry.case.json) | [Compared](examples/retry.result.json) | Last attempt saves 40 tokens but the full sequence costs 15 more |
| [Recovery](examples/recovery.case.json) | [Compared](examples/recovery.result.json) | Selected pair uses 7 + 5 tokens; including the failed 13 gives 25 |
| [Partial](examples/partial.case.json) | [Incomplete](examples/partial.result.json) | A previous success cannot fill the missing side of a retry |
| [Fault](examples/fault.case.json) | [Fault](examples/fault.result.json) | A failed attempt is not a wrong answer |
| [Identical](examples/identical.case.json) | [Inconclusive](examples/identical.result.json) | Identical briefs cannot show an effect of changing the brief |

## Record a case

The [case schema](case.schema.json) defines one JSON object. Assign a stable case ID
and a revision that pins the task and starting state. Fix model, backend, effort,
tool access and policy, including pricing and stopping rules. Record only runs for
that case and revision. The runner sets the case `pair_id` to the attempt it authorized
for comparison. Set each run's `pair_id` from its own authorization, and `id` to its
unique run ID. Never infer pairing from arrival order. Keep earlier runs for accounting.
Keep the expected decision out of the agent's input. Use `no-decision` as an ordinary
answer when the correct action is to defer. Use `null` for a machinery failure only.

For each attempt, record the lowercase SHA-256 fingerprint of the exact input bytes
sent to the agent, not the name of a requested configuration. If delivery is unknown,
do not claim a verified pair. Different fingerprints establish different bytes, not
what the agent understood or whether the intended evidence caused a change.
Keep the input record with the result: a result alone cannot reconstruct the settings.

Use integer counts in decimal notation without exponents. See the [metric definitions](metrics.json).
Use `measured` only for actual observations; never mix simulated and measured attempts.
Do not compare token counts across different counting conventions. These counts do not
measure unique facts, independent discovery or quality of a final patch.

## Grade and compare

1. Reject malformed records, duplicate JSON keys, conflicting uses of a run ID and
   multiple run IDs for the same side of a pair. Keep conflicting records in the runner
   for inspection and publish no comparison. Ignore a repeated identical record.
   A genuine retry needs a new pair ID and new run IDs.
2. Select only runs matching the case `pair_id`. Compare each decision exactly with the
   answer key. Never substitute a previous success. A side with only earlier runs has
   `null` selected ID, correctness and selected usage; a side with no runs is `null`.
   Record selected usage separately from the sum of all distinct runs on that side. Include failures. An omitted measurement makes that total unknown (`null`),
   not zero. Other totals remain usable.
3. Apply these checks in order: a missing side gives `incomplete`; a selected failure
   gives `fault`; equal selected fingerprints give `inconclusive`. Otherwise report
   `compared`. Set `same_input` to `null` if either side is absent.
4. Only for `compared`, subtract baseline from treatment. Use selected correctness
   (1 or 0) and total usage. A correctness change of zero can mean both were wrong.
   Missing totals make the corresponding change unknown. Never trade a wrong answer
   for lower cost in a combined score. See the [result schema](result.schema.json).

Schemas check structure. The examples check scoring. Neither proves that a runner
captured every attempt, recovered after a crash or published a result only once.
For a rollout decision, repeat the experiment on representative tasks, alternate
order and inspect regressions. One pair is not evidence of a general improvement.

## Use a data release

Pin one release for the whole experiment. Check the SHA-256 of the manifest against
an independently supplied digest, then check exact file membership and every listed
file hash before use. Keep the directory unchanged. Report the digest, format version,
synthetic reproducer and expected versus observed result with feedback. Do not send
private briefs, traces or answer keys.
