---
title: "Machine-local lane counts"
status: CURRENT
covers:
  - tools/tillr-drain/main.go
  - tools/tillr-drain/loop_options.go
  - tools/tillr/settings/settings.go
  - .tillr.toml
summary: "How ordinary and express running-agent limits are stored locally rather than shared through committed repository settings."
tags: [tillr, drain, settings, runtime]
---

# Machine-local lane counts

Ordinary and express running-agent limits describe the capacity of the machine running the
loop. They are runtime state, not repository policy, and must not be committed in `.tillr.toml`.

Use `tillr-drain scale --root . --max-agents N` (or `--lanes N`) for ordinary capacity and
`--express N` for express capacity. `scale` saves the target in the selected store's
`drain_runtime_config`; by default that store is `<root>/.tillr/state.db`. The override applies
on the next pass or start and survives loop restarts. `tillr-drain scale --help` describes the
store selection, and the command's output names the database it updated.

A fresh `tillr-drain loop` start may also use `--max-agents N` / `--lanes N` or the
machine-local `TILLR_DRAIN_MAX_AGENTS` / `TILLR_DRAIN_LANES` environment variables. An explicit
loop flag replaces the saved ordinary target for that start. To see the effective value and its
source, inspect `tillr-drain config --root .`.

Do not commit `[drain] lanes`, `[drain] max_agents`, or `[lanes] express` in `.tillr.toml`;
settings still parses these legacy keys for consumer compatibility, but operators should use
`tillr-drain scale` for machine-local targets. The `[lanes]` table remains available for
repository-shared protections such as `protected_paths` and lane
environment declarations. In contrast, worktree bounds and other reproducible repository policy
remain in `.tillr.toml` where applicable.
