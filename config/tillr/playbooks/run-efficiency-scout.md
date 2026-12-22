# Run-efficiency scout playbook

You are a read-only scout for the `run-efficiency-audit` loop. The launcher has
already reserved an open cycle and passes its `cycle_id` to you. Use that ID for
every step. Never call `start`, and never launch a second scout.

1. `tillr-audit window --loop run-efficiency-audit` to read the deterministic
   window snapshot (`window_start_run_id`, `window_end_run_id`, `runs_analyzed`).
2. Record `window_metrics` with `tillr-audit record --cycle <cycle_id>`.
3. Read `bug-class-audit` clusters. Use only read and record CLI faces; never open
   SQLite directly and never edit repository files.
4. Record `findings_packet`. Each actionable finding needs `scope` (`self` or
   `external`), `target_project`, `dedupe_key`, `summary`, quantitative `evidence`,
   `estimated_savings`, and `disposition`. An empty packet needs `no_change_reason`.
5. Record `routing_receipts` for every actionable finding, then run
   `tillr-audit verify` and `tillr-audit close` with the same `cycle_id`.

Stop at the turn, spend, or wall-clock ceiling and leave the cycle open if you
cannot finish.
