# `git-lean` charter

`git-lean` is a minimal Git-landing charter for `tillr`. It keeps the SQLite queue, isolated
worktree staging, gate, and squash landing. It drops the multi-stage ceremony of the default
pipeline, so an item goes from `in-queue` to a worker, an optional judge, and then a landing.

The charter ships two workflows:

- [`single-worker@v1.json`](workflows/single-worker@v1.json): one `work` stage on seat `build`
  with `access: "write"`.
- [`work-then-judge@v1.json`](workflows/work-then-judge@v1.json): a `work` stage on seat `build`
  with `access: "write"`, then a `judge` stage on seat `review` with `access: "read_only"`. One
  edge joins `work` to `judge`.

It omits the `classify`, `design`, `plan`, `scout`, and compliance stages, the conflict-answer
loop, and any post-gate loop. Items have no prerequisites, so they dispatch straight from
`in-queue`. The charter completes by landing (`completes: "landing"`), keeps finished items
(`retention: "keep"`), and sets no hooks (`hooks: null`).

## State machine

[`definition.json`](definition.json) declares these states:

| State | Role |
| --- | --- |
| `not-started` | Initial state. Not yet ready for dispatch. |
| `blocked` | Waiting on something outside the queue. |
| `in-queue` | Ready state. The drain dispatches items from here. |
| `landed` | Finished. The work landed on trunk. |
| `resolved-elsewhere` | Finished. The work was done by other means. |
| `closed` | Finished. The item was closed without landing. |

`landed`, `resolved-elsewhere`, and `closed` are the finished states. The charter has no `stopped`
state.

## Seats

The shipped workflows use two seats:

- `build` runs the `work` stage and writes the commit.
- `review` runs the `judge` stage in `work-then-judge@v1.json` and reads the result without writing.

The seat names `repair`, `audit`, and `triage` do not appear in these workflows. Add a stage
that names one of them only when a workflow needs it.

## Adopt the charter

You can point a repository at the shipped files or copy them into the repository's own config
tree. Either way, keep the `brief_template` path in [`definition.json`](./definition.json) valid for the place where
`tillr` runs.

1. Initialize the store with the charter:

   ```sh
   tillr store init --store .tillr/state.db --definition config/tillr/charters/git-lean/definition.json
   ```

2. Check both workflows. The check reports nodes, depth, and fan-out:

   ```sh
   tillr drain workflow check config/tillr/charters/git-lean/workflows/single-worker@v1.json
   tillr drain workflow check config/tillr/charters/git-lean/workflows/work-then-judge@v1.json
   ```

3. Start the drain with the charter's brief template:

   ```sh
   tillr drain loop --root "$PWD" --store "$PWD/.tillr/state.db" \
     --brief-template config/tillr/charters/git-lean/brief-template.md
   ```

Pair the charter with a bounded fast gate for the repository. `git-lean` lands only what the
gate passes, so a slow or unbounded gate stalls every lane. Keep the fast gate within a time
budget your lanes can afford, and run the full suite outside the landing path. This charter
does not configure a shared-dependency pool. Leave `[[pool.shared_deps]]` out of this charter
unless your repository's own `.tillr.toml` sets it.

For background on what a charter declares, read the [charters guide](../../../../docs/guide/charters.md).

## Verify the charter

From a repository configured with this charter, validate the `[charter]` definition and its
workflow definitions with the doctor command:

```sh
tillr doctor --root .
```

Verify the Pi footer projection from the same checkout:

```sh
tillr-view statusline --store .tillr/state.db --json
```

The charter's tests live in
[`git_lean_charter_test.go`](../../../../tools/tillr-drain/drain/git_lean_charter_test.go).
They load [`definition.json`](./definition.json), check both workflows, and run the single-worker and
work-then-judge paths end to end. Run the charter tests from the `tools/tillr-drain` module:

```sh
go test ./drain -run TestGitLeanCharter -count=1
```

Run the repository's fast checks on the committed change:

```sh
just fast-checks
```
