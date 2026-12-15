# `git-lean` charter

Minimal Git-landing charter for `tillr`. It keeps the SQLite queue, isolated
worktree staging, gate, and squash landing while omitting multi-stage ceremony.
It ships two workflows, Stage 0 and Stage 1:

- **Stage 0, [`single-worker@v1.json`](workflows/single-worker@v1.json):** one `work`
  stage (`kind: "agent"`, `seat: "build"`, `access: "write"`).
- **Stage 1, [`work-then-judge@v1.json`](workflows/work-then-judge@v1.json):** `work`
  (`seat: "build"`, `access: "write"`) followed by `judge` (`seat: "review"`,
  `access: "read_only"`), joined by one edge `work` -> `judge`. Two nodes, depth 2, max out-degree 1, expansion depth 0.
- **No extra stages or loops:** no `classify`, `design`, `plan`, `scout`, `conflict-answer`,
  or post-gate compliance loops.
- **No prerequisites:** `prerequisites` is `[]`, so items dispatch directly from `in-queue`.
- **Completion:** `completes: "landing"`, `retention: "keep"`, `hooks: null`.

## Bundle layout

- [`definition.json`](definition.json): lifecycle states, transitions, `completes: "landing"`, and `brief_template`.
- [`workflows/single-worker@v1.json`](workflows/single-worker@v1.json): Stage 0, single `work` agent stage on `seat: "build"`.
- [`workflows/work-then-judge@v1.json`](workflows/work-then-judge@v1.json): Stage 1, `work` then `judge` on `seat: "review"`.
- [`brief-template.md`](brief-template.md): minimal ten-section worker brief template compatible with adapter preflight.

## Usage

Initialize a store with this charter, check its workflow, and point `tillr-drain` at its brief template:

```sh
tillr store init --store .tillr/state.db --definition config/tillr/charters/git-lean/definition.json
tillr drain workflow check config/tillr/charters/git-lean/workflows/single-worker@v1.json
tillr drain workflow check config/tillr/charters/git-lean/workflows/work-then-judge@v1.json
tillr drain loop --root "$PWD" --store "$PWD/.tillr/state.db" \
  --brief-template config/tillr/charters/git-lean/brief-template.md
```
