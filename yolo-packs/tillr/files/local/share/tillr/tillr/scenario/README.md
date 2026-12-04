# Throwaway Scenario Runner (`tillr-scenario`)

`tillr-scenario` is a repository-internal developer tool for creating, staging, running, and checking hermetic, offline multi-run scenarios against the real `tillr`, `tillr-drain`, `tillr-run`, `tillr-loop`, `tillr-gate`, and `tillr-land` binaries using scripted fakes (`tools/tillr/fakes`).

Per [`OQ-SF1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-scripted-fakes.md#OQ-SF1) Option A, `tillr-scenario` is exposed via `.justfile` (`just tillr-scenario ...`) and `go run -C tools/tillr ./cmd/tillr-scenario ...`, leaving `tillr`'s public CLI noun list in `tools/tillr-cli/main.go` unchanged.

## Entry Point

```sh
just tillr-scenario <run|stage|check|list> [flags]
```

Equivalent direct invocation:

```sh
go run -C tools/tillr ./cmd/tillr-scenario <run|stage|check|list> [flags]
```

## Workflows

### `list` — List built-in scenario bundles

```sh
just tillr-scenario list [--testdata <dir>]
```

Lists available scenario bundles under `tools/tillr/scenario/testdata/` (or `--testdata <dir>`) with their descriptions.

### `run` — Run a scenario end to end

```sh
just tillr-scenario run --scenario <name-or-path> --backend <target|all> [--dir <path>] [--lanes <n>] [--keep]
```

- `--scenario`: Scenario bundle name under `tools/tillr/scenario/testdata/` (default `planned-build-happy`) or path to a scenario directory / `scenario.json`.
- `--backend`: Target backend (`native`, `native-bedrock`, `pi`, `claude`, `agy`, `muse`, `mixed`, or `all`; default `native`).
- `--dir`: Optional directory for the throwaway world. When omitted, a temporary directory is created and removed on a clean pass unless `--keep` is set (or a failure occurs, in which case the world is kept for inspection).
- `--lanes`: Ordinary lane count for `tillr drain loop` (default `1`).
- `--keep`: Keep the temporary throwaway world after a passing run.

Example:

```sh
just tillr-scenario run --scenario planned-build-happy --backend native
```

### `stage` — Stage a throwaway world for manual stepping and inspection

```sh
just tillr-scenario stage --scenario <name-or-path> --backend <target> --dir <path> [--serve]
```

Creates the throwaway world at `--dir` (isolated Git repo, `.tillr/state.db`, `git-global.gitconfig`, `env.sh`, compiled policy, and `PATH` shims) and files the scenario's items, stopping before `tillr drain loop` starts.

- `--dir` is required.
- Pass `--serve` to keep the loopback fake provider and quota server running in the foreground until interrupted (`SIGINT`/`SIGTERM`).

Example:

```sh
just tillr-scenario stage --scenario planned-build-happy --backend native --dir "$YOLO_DURABLE_DIR"/my-scenario
. "$YOLO_DURABLE_DIR"/my-scenario/env.sh
cd "$YOLO_DURABLE_DIR"/my-scenario/repo
tillr item list
```


A world that was staged but never drained fails `check` on its first unmet assertion; run the drain (or use `run`) first.
### `check` — Re-check assertions and dialect contracts on a world

```sh
just tillr-scenario check --dir <path>
```

Re-evaluates the scenario's `expect` assertions and validates every captured stream and session file under `<dir>/fake-state/captures/` against its `DialectContract`.

Example:

```sh
just tillr-scenario check --dir "$YOLO_DURABLE_DIR"/my-scenario
```

## Inspecting a Throwaway World

Sourcing `<dir>/env.sh` configures `PATH`, `GIT_CEILING_DIRECTORIES`, `GIT_CONFIG_NOSYSTEM`, `GIT_CONFIG_GLOBAL`, and `TILLR_CONFIG_DIR` so ordinary `tillr` read faces operate on `<dir>/repo` without touching the outer repository checkout:

- `tillr item list` / `tillr item show --item <id>`
- `tillr store check` / `tillr store events`
- `tillr drain why` / `tillr drain plan` / `tillr drain policy`
- `tillr run status` / `tillr run lanes`
- `tillr view status` / `tillr view waiting` / `tillr view lanes` / `tillr view events`
- `tillr watch` / `tillr trace`
