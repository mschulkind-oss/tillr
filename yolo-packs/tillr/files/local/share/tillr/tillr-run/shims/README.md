# Lane shims

Shell programs that `tillr-run` stages in front of a lane worker's `PATH` (a **shim** is a small
wrapper that checks one command's arguments, then runs the next program of that name). The design is
[`docs/reference/tillr-lane-shims.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-lane-shims.md); the framework
(staging, `config.env`, refusal log, bypass) is [`lib/shim-lib.sh`](./lib/shim-lib.sh).

| Shim in `bin/` | Rule file | Refuses |
|---|---|---|
| `pkill`, `killall` | none | every call (they match processes by name) |
| `kill` | [`lib/kill.sh`](./lib/kill.sh) | `0`, `-1`, and any pid or process group this run did not start; [`lane-bash-env.sh`](./lane-bash-env.sh) carries the same rule into `bash -c` as a `kill()` function |
| `git` | [`lib/git.sh`](./lib/git.sh) | protected refs, push, `pull`, `receive-pack`, `rebase` onto the trunk or any commit outside the lane's `<effective_base>..HEAD` range (rule `rebase`; `--root` and rebasing another branch too; `--abort`/`--continue`/`--skip`/`--quit` and intra-branch rebases stay allowed; the floor is `effective_base_sha` in `rebased-base.json` in the run's durable directory, else `TILLR_GOAL_BASE`), worktrees outside scratch and maintenance, only in the live repository and only when `TILLR_GIT_LANDING=1` |
| `rm`, `mv`, `cp`, `ln`, `install`, `truncate` | [`lib/paths.sh`](./lib/paths.sh) | shared git state, `.tillr/`, sibling lanes, the repository root outside the target directory, and any repository-declared `.tillr.toml` `[lanes] protected_paths` ([`docs/reference/tillr-shared-install-paths.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-shared-install-paths.md)); the one exception is the run's own spilled TMPDIR (a `spill-*` directory directly under the repository's `.yolo/` spill root), pinned as `TILLR_SPILL_TMPDIR` in `config.env`, whose contents stay removable (the spill root and the rest of `.yolo/` stay protected) |
| `sqlite3`, `tillr`, `tillr-*` | [`lib/store.sh`](./lib/store.sh) | the live loop store and the repository root |
| `just` | [`lib/just.sh`](./lib/just.sh) | the repository's lifecycle recipes (`done`, `tillr-build`, `tillr-roll`, `tillr-keep`, `tillr-restart`, `pack-docs`) |

The scripts are POSIX `sh`: they must run under `dash` as well as `bash`. Tests are in
`run/lane_shims_rules_test.go`.
