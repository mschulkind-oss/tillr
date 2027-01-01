---
name: replay-driven-repair
description: Use when repairing a failed or stalled tillr run by capturing its inputs, reproducing the failure on current code, and proving the repaired loop reaches terminal settlement.
---

# Replay-driven repair

1. **Snapshot before intervening.** Before clearing holds, retrying, or editing, run `tillr-bench closed-loop snapshot --item <id> --out <bundle>` from the repository root. Use a new output directory. Record the input digest and preserve the referenced run artifacts separately; the snapshot does not copy raw transcripts. List missing historical evidence explicitly. Do not infer a missing verdict or recreate an artifact and present it as original.
2. **Establish `before` on current `HEAD`.** Rerun the captured scenario from a clean, disposable worktree using current code and fresh replay state. Record the revision, inputs, command, and actual outcome. For a single frozen case, follow [Run a focused replay](../../../docs/reference/closed-loop-benchmark.md#run-a-focused-replay). If an earlier fix already made the scenario green, record that win and move to the next candidate. Never manufacture a red result.
3. **Read the whole failure.** Read the full raw transcripts, tool output, and ordered store events, not just a summary. Use the three legs of [five-whys](../five-whys/SKILL.md): what caused the failure, why the test or gate missed it, and why runtime detection or recovery did not settle it. Separate observed facts from hypotheses.
4. **Fix the mechanism, not the symptom.** Make the smallest structural change that removes the cause. Add a negative control that still refuses an invalid candidate or fails when the fixed mechanism is absent. Passing by skipping a check is not a repair.
5. **Prove terminal completion.** Replay `before` and `after` from identical inputs with fresh state in each arm; vary the repair, not the scenario. Follow child work, independent gates, landing, and parent settlement. A `question` or `design` handoff is a useful checkpoint, never end-to-end completion. Report the last proven state if the loop stops short.
6. **Keep the replay executable.** Put the portable fixture under `tools/tillr/bench/testdata/closed-loop/<case>/` and include executable assertions there or link to named Go tests. Record revisions, proof commands, outcomes, negative controls, and omissions in a tracked `docs/reference/*-replay-record.md`. Cite tracked material, never `.yolo`, `scratch/`, or `/tmp/` paths.
