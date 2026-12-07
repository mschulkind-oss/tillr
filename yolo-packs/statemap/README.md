# The statemap pack

This pack ([`pack.json`](./pack.json)) delivers `statemap`, a standalone state-machine specification verifier, Markdown/Mermaid exporter, and Go router generator, to any workspace or yolo jail that selects it without pulling `yolo-packs/tillr`.

| What | Where it lands | Produced by |
| :--- | :--- | :--- |
| The `tools/statemap` Go module source | `~/.local/share/statemap/` | `just pack-sync`, checked by `just pack-sync-test` |
| The lazy-building `statemap` launcher on `PATH` | `~/.local/bin/statemap` | [`programs/statemap/run`](./programs/statemap/run) |
| The [`statemap`](./skills/statemap/SKILL.md) skill | each agent's skill directory | [`skills/statemap/SKILL.md`](./skills/statemap/SKILL.md) |

## How the launcher works

[`programs/statemap/run`](./programs/statemap/run) ships zero compiled artifacts. On invocation it selects the source tree in order:

1. `STATEMAP_SOURCE_ROOT` (must be an absolute path to either the `statemap` module or a repository root holding `tools/statemap/`)
2. The main checkout's `tools/statemap/` (discovered via `git rev-parse --path-format=absolute --git-common-dir`)
3. The installed pack copy at `~/.local/share/statemap/`

It builds `CGO_ENABLED=0 go build ./cmd/statemap` once per source digest into `${XDG_CACHE_HOME:-$HOME/.cache}/statemap/bin/statemap-<digest>`, reuses the cached binary on subsequent runs when the source tree fingerprint is unchanged, and `exec`s it directly in the caller's working directory.

## Syncing and checking

```sh
just pack-sync
just pack-sync-test
yolo pack lint yolo-packs/statemap
```
