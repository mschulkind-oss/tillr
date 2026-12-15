# `git-lean` charter

Minimal 1-node Git-landing charter for `tillr`. It keeps the SQLite queue, isolated
worktree staging, gate, and squash landing while omitting multi-stage ceremony:

- **One workflow stage:** `work` (`kind: "agent"`, `seat: "build"`, `access: "write"`).
- **No extra stages or loops:** no `classify`, `design`, `plan`, `scout`, `conflict-answer`,
  or post-gate compliance loops.
- **No prerequisites:** `prerequisites` is `[]`, so items dispatch directly from `in-queue`.
- **Completion:** `completes: "landing"`, `retention: "keep"`, `hooks: null`.

## Bundle layout

- [`definition.json`](definition.json): lifecycle states, transitions, `completes: "landing"`, and `brief_template`.
- [`workflows/single-worker@v1.json`](workflows/single-worker@v1.json): single `work` agent stage on `seat: "build"`.
- [`brief-template.md`](brief-template.md): minimal ten-section worker brief template compatible with adapter preflight.

## Usage

Initialize a store with this charter, check its workflow, and point `tillr-drain` at its brief template:

```sh
tillr store init --store .tillr/state.db --definition config/tillr/charters/git-lean/definition.json
tillr drain workflow check config/tillr/charters/git-lean/workflows/single-worker@v1.json
tillr drain loop --root "$PWD" --store "$PWD/.tillr/state.db" \
  --brief-template config/tillr/charters/git-lean/brief-template.md
```
