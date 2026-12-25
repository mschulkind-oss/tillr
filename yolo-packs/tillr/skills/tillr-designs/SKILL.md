---
name: tillr-designs
description: Read tillr's design documentation from another repository - what tillr does today, what is built, partly built, designed or still open, and which surfaces are stable enough to depend on. Use when your project consumes tillr (a pipeline with its own store, or anything that calls its binaries, store, hooks or reports), when you need to check whether a behavior is live or still proposed, or when you want to send tillr comments or requests.
---

# Reading tillr's designs from another repository

tillr is the owner's work-queue toolset: eight command-line binaries over one SQLite store.
It separates general queue, run, and workflow machinery (**the core**) from each per-use
**charter** (`definition.json` and hooks). The `git-landing` charter is the default; custom
`completes: "hook"` charters can finish without Git or a gate.

## Where the files are

- `~/.local/share/tillr/docs/tillr/design-status.md` is the status index. Start here.
- `~/.local/share/tillr/docs/tillr/roadmap.md` orders remaining work and open rulings.
- `~/.local/share/tillr/docs/design/` holds design documents named by the status index.
- `~/.local/share/tillr/<module>/README.md` documents each Go module. Binaries expose live
  flags through `--help`; it wins over an older design copy.
- `~/.local/share/tillr/docs/snapshot.json` names the delivered design snapshot.

Use this cadence: `<module>/` and installed binaries move on `just pack-sync`; `docs/` is a
dated snapshot refreshed by `just pack-docs`. A design copy may differ from live code. Do not edit
files under `~/.local/share/tillr/`; they are overwritten by sync or snapshot delivery.

## Reading order

1. Read `docs/tillr/design-status.md`, then `docs/tillr/roadmap.md`.
2. Run `tillr/examples/recorded-verdict/README.md` for the worked non-Git example.
3. Read `docs/reference/tillr-separable-parts.md`: stable Section 2.1, internal Section 2.2,
   then Section 7 (consumer requests). Read charter scope in Section 1.3.
4. Read `docs/design/tillr-core-and-git-landing.md`, Sections 1, 4, 5, 6 and 8. Section 8.5
   lists unbuilt units. Pair it with `tillr/definition/README.md` for `definition.json` and
   `complete-item` hooks.
5. For document-fed work, read `docs/design/tillr-intake-paths.md`.

## Status rules

- **Built:** The status index and live code support the claim.
- **Partly built:** Read the document's status paragraph and the named remaining unit.
- **Designed, not built:** Do not build on the promise until code exists.
- **Open questions:** Do not choose an answer; send it to the owner for ruling.
- **Parked:** Do not make the parked scope active in a consumer plan.

Check `~/.local/share/tillr/<module>/README.md` and `<binary> --help` when code is newer than
`docs/snapshot.json`. Depend on the stable surface below, not implementation internals.

## Stable surface

- Calling `tillr <noun> <face>` or `tillr-<noun> <face>` with explicit paths.
- Consumer faces on `store` (`init`, `check`, `events`), `item` (`apply`, `list`, `show`, `state`, `close`, `reopen`, `verdict`, `judge`, `decision`, `mail`), `run` (`exec`, `status`, `lanes`,
  `release`), `view` (`status`, `events`, `waiting`, `passes`, `lanes`, `running`), `drain`
  (`why`, `plan`, plus `once` and `loop` on your own store and root), and no-store `gate`
  (`change`, `plan`, `shadow`).
- Exit codes `0..5`, plus gate exit `6` (`stalled`).
- `record_version: 1` JSON envelopes, `item.record`, `run.request`, `run.record`, item verdict
  outputs, event envelopes, `TILLR_*` variables, and `definition.json` plus `complete-item` hooks.

Moving and internal surfaces include Go packages, SQLite schemas, hold-reason strings, formatted
view text, `.tillr/loop`, and repository-specific glue. Never read or write `state.db` with SQL.

## Sending tillr a request

Do not edit the delivered copies. Put comments or requests in a tracked document in the consumer
repository and tell the owner where it is.

1. Number each entry and record the behavior run or read, snapshot commit, binary build if newer,
   and date.
2. Exercise `recorded-verdict` and cover store events/views, cross-repository filing and outcomes,
   first-adopted surfaces, breaking-change sensitivity, and recovery in an inaccessible consumer.
3. Learn the existing answer in Section 7 of `docs/reference/tillr-separable-parts.md`; the next
delivered snapshot carries maintainer answers.
