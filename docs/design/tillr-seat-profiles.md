---
title: "Drain Seat Profiles and One-Command Switching"
status: in-review
stage: DESIGN
updated: 2026-12-03
tags:
  - tillr
  - drain
  - backend-policy
  - design
summary: "A seat profile is a named, complete backend policy for the drain. Profiles are a person's own files: they live one file per name (backend-policy.<name>.json) in a per-user directory outside any repository, reach a machine by a personal pack or by hand, can be selected as one profile or an ordered list at startup by CLI option (--policy, --profile, --profiles), .tillr.toml ([drain] policy, profile, profiles), or environment variable (TILLR_DRAIN_POLICY, TILLR_DRAIN_PROFILE, TILLR_DRAIN_PROFILES) under the uniform loop start-options rule, and are listed and switched with one command and no restart, with a hold that keeps a defined profile from being selected. Slices 1 and 2, ordered profile lists, in-flight session safety, initial active-profile read surfaces, and tasks sp1 through sp3 (summary/hold/example, drain.json and sole-profile rungs, tillr drain profile list/show/use, and live seat_profile reload) are built; tasks sp4 through sp7 in tillr-seat-profiles-plan.md build the rest (config/tillr/seats.json, tillr drain config and remaining refusal surfaces, doc updates, and D-DSP20 fresh-session interrupted-run routing) with no question wait while two questions on the owner's personal Claude profile stay open."
next: "Drain tasks sp4 through sp7 from tillr-seat-profiles-plan.md (sp1 through sp3 shipped in 44e4f274, c926753e, b37fa208; no question wait); the owner rules OQ-DSP1 and OQ-DSP2 for the personal claude-sub file."
depends-on:
  - ./tillr-live-drain-config.md
  - ../reference/tillr-quota-profile-switching.md
  - ../reference/tillr-per-step-question-holds.md
  - ../reference/tillr-claude-backend.md
vantage:
  status-chip: true
---

# Drain Seat Profiles and One-Command Switching

**Status:** 2026-12-03 (`8c0bd2ac8c26`). Partly built, with companion implementation plan in [`tillr-seat-profiles-plan.md`](./tillr-seat-profiles-plan.md): Slice 1 (`e1590b4ecd38`) shipped `ResolveConfigDir`, `ListProfileNames` and `ResolveProfilePath` in [`tools/tillr-drain/drain/profile.go`](../../tools/tillr-drain/drain/profile.go), `--profile <name>` in [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go), and `[drain] profile` in [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go); Slice 2 (`d8d8fa65f79e`, [`D-DSP19`](#D-DSP19)) shipped uniform `TILLR_DRAIN_<OPTION>` environment defaults and `[drain] <option>` keys in [`loop_options.go`](../../tools/tillr-drain/loop_options.go) with `StartOptions` in `PolicyState` and `tillr drain policy`; [quota profile switching](../reference/tillr-quota-profile-switching.md) (`40a6ef03fa9c`, `b66f99ad3989`, `67086b705273`, `ee4d4c67f8fb`, `8ee8f09ce437`) shipped ordered multi-profile lists (`--profiles`, `[drain] profiles`, `TILLR_DRAIN_PROFILES`), [`D-DSP6`](#D-DSP6) in-flight session/escalation/quota-handoff scoping, and active-profile output in `tillr drain policy`, `tillr view status` and `ObservatoryHeaderBar.tsx`; `sp1` (`44e4f274`) shipped `about`/`summary`/`hold`/`example` on `Policy`, `"example": true` and built-in `"run-<dialect>"` adapter names in [`config/tillr/backend-policy.json`](../../config/tillr/backend-policy.json), shared resolution with `tillr-drain examine`, the `drain.json` (`user-default`) and `sole-profile` rungs, held/example refusal on dispatching faces, and the skipped-rungs startup line and multi-rung refusal report; `sp2` (`c926753e`) shipped `tillr drain profile` (`list`, `show`, `--json`) in [`profile_face.go`](../../tools/tillr-drain/profile_face.go) and [`profile_report.go`](../../tools/tillr-drain/internal/policy/profile_report.go); and `sp3` (`b37fa208`) shipped `seat_profile` in `drain_runtime_config`, `tillr drain profile use` (`<name>...` and `--file <path>`), rung 2 (`operator`) precedence, and pass-boundary live reload via `RefreshPolicyWithStore` in [`policy_reload.go`](../../tools/tillr-drain/internal/policy/policy_reload.go). Still unbuilt (`rg 'seats\.json|SeatCatalog' tools config -g '!*.md'`, `rg 'case "config"' tools/tillr-drain/main.go`, `rg 'Summary.*json:"summary' tools/tillr-drain/internal/policy/policy_reload.go`, `rg '\[reload refused\]|custom \(' tools/tillr-view/`, and `rg 'ResolveInterruptedBackend' tools/tillr-drain` all return nothing): `config/tillr/seats.json` (`sp4`), `tillr drain config` and remaining refusal/custom-policy read surfaces (`sp5`), the walkthrough and [`OQ-TC2`](./tillr-convergence.md#OQ-TC2) doc updates (`sp6`), and routing fresh-session restarts of interrupted runs to the seat's current backend when the seat moved while keeping unmapped backend rows open (`sp7`, [`D-DSP20`](#D-DSP20)).

> **In short.** Give each complete assignment of seats to backends a name, keep one file per name in the person's own configuration directory outside any repository, and let one command switch a running drain between them. A profile can be defined and held, so it is checked whenever it is read but cannot be selected.

**Why it matters.** Which model fills which seat is a personal, per-machine choice, so it does not belong in a repository. A path on a command line names nothing an operator can read back, a defined-but-unproven assignment can be selected by accident, and every policy file repeats the same seat list.

**The shape.** A seat catalog in the repository, a per-user directory of profile files that a personal pack or a person fills, one lookup order with a startup report, one key in the drain's runtime configuration table, and a `tillr drain profile` face.

**Cost.** One resolver shared by the loop and the recovery command, one face, and two fields on the policy snapshot the read faces already show. It forecloses a tracked policy that names no model, and it takes profiles out of the gate's reach: a profile is checked when tillr reads it, not on every test run.

**Start at [§2](#2-boundary-and-vocabulary-what-a-seat-profile-is-and-is-not)** for what a profile is, [§3](#3-where-named-profiles-live-and-how-they-are-checked) for where one lives and how it gets there, then [§4](#4-listing-showing-and-selecting-profiles-inside-live-drain-config) for the lookup order and the command.

**Needs your ruling:** [OQ-DSP1](#OQ-DSP1), [OQ-DSP2](#OQ-DSP2) (both govern the owner's personal `claude-sub` file outside this repository; tasks `sp1`–`sp3` are built and remaining tasks `sp4` through `sp7` in [`tillr-seat-profiles-plan.md`](./tillr-seat-profiles-plan.md) wait on neither, nor on [`OQ-FB8`](./tillr-fallback-inventory.md#OQ-FB8)).

**Reads with:** [Implementation plan](./tillr-seat-profiles-plan.md), [tillr-live-drain-config.md](./tillr-live-drain-config.md) (the runtime configuration table, its precedence and the reload at a pass boundary, which this design uses), [tillr-quota-profile-switching.md](../reference/tillr-quota-profile-switching.md) (ordered profile lists and automatic subscription quota switching), [tillr-fallback-inventory.md](./tillr-fallback-inventory.md) ([OQ-FB8](./tillr-fallback-inventory.md#OQ-FB8) on continuing interrupted runs in their recorded session and row `X10` in [§3](./tillr-fallback-inventory.md#3-the-inventory) on keeping a saved share draw), [tillr-per-step-question-holds.md](../reference/tillr-per-step-question-holds.md) (planning repository tasks ahead of personal-profile questions), [tillr-claude-backend.md](../reference/tillr-claude-backend.md) (the `run-claude` adapter and the subscription's quota windows), and [tillr-convergence.md](./tillr-convergence.md) (whose [OQ-TC2](./tillr-convergence.md#OQ-TC2) this design revises).

## 1. Context and Goal

A running `tillr-drain` loop takes `--policy <path>` (or `--profile <name>` / `--profiles <list>`); with none it reads `config/tillr/backend-policy.json` in the repository it operates, which this repository ships as an example with placeholder models, so a loop started here with no flag has nothing it can run. The owner's own policies (an OpenRouter one, a Bedrock one, a Copilot Gemini one and two Claude ones) were tracked beside it until 2026-11-24 and now live outside the repository. Each file maps the drain's fifteen workflow seats (`design`, `plan`, `build`, `edit`, `test-write`, `docs`, `review`, `verify`, `tricky`, `scout`, `classify`, `compliance`, `test-run`, `triage` and `mechanic`) to backend rows, and a backend row names an adapter program, a model route and an effort level. The file also holds the default backend (per-seat automatic `escalate` ladders were removed in `3ec96100`, where `Policy.CheckEscalate` refuses any non-empty `escalate` entry and tested `seat` obstacles route directly to the `design` seat).

Four things make a raw path the wrong surface for an operator:

1. **A personal choice with no personal place.** The owner said on 2026-11-24 that these seat profiles are "personal preference" and belong with a person's own configuration, and "we also need to have a way to ship profiles from a personal pack into jails or with manual staging somewhere for other setups" (`D-DSP10`, `D-DSP11`). Until `e1590b4ecd38`, the only place tillr looked unasked was inside the repository.
2. **Paths, not names.** Without named profiles, nothing in `tillr view status`, the observatory header or the loop's events named the active assignment, `tillr drain policy` printed only a hash and a file path, and pointing a running drain at a different file meant restarting the loop with a new flag.
3. **No way to define a profile and hold it.** A policy file on disk carries neither a name nor anything that stops it from being selected before the backend it depends on is proven.
4. **The seat list is repeated.** Every policy file repeats the same `read_only_seats` and `seat_purposes` blocks so that worker briefs can render the repository's seat list. Adding a seat means the same edit in every file.

This design settles what a named seat profile is, where profiles and the shared seat definitions live, how a profile reaches a machine, in what order the loop looks for a policy and what it says about the one it took, what the repository's example file is for, how profiles are listed, shown and switched inside [the live drain configuration](./tillr-live-drain-config.md) without restarting the drain, what happens to runs and sessions in flight, how the active profile is shown, the first two profiles, and how named profiles revise [OQ-TC2](./tillr-convergence.md#OQ-TC2).

## 2. Boundary and Vocabulary: What a Seat Profile Is (and Is Not)

A **seat profile** *(coined here)* is a named, complete **backend policy** for `tillr-drain`: a file `backend-policy.<name>.json` in the person's own tillr configuration directory ([§3.2](#32-per-user-profile-directory-configtillrbackend-policynamejson); `D-DSP18`, the designer's decision from an operator request, which the owner may overturn) that binds a name such as `copilot-gemini` to a full map from every seat the operated repository declares, plus the default backend for an item with no seat, to backend rows. A backend row names the adapter, the model route, the effort level, the fallback list, optional proportional shares, the escalation order, the quota probe settings and the baseline concurrency caps.

Four boundaries separate it from its neighbors:

- **Not part of a repository.** A profile names models, and which models a person's credentials reach is a fact about that person's machines. This repository tracks the seat catalog and one example, and tillr never looks inside a repository for a named profile (`D-DSP10`).
- **Not a model set inside one harness.** A harness may define sets of models for the sub-agents of one interactive session (pi reads its own from `~/.pi/agent/seat-profiles.json`, a different file with a similar name). Those sets never govern what `tillr-drain` dispatches, and cannot move a seat between `run-pi` and `run-claude`.
- **Not a host's agent profile.** A host's agent profile sets the defaults of interactive sessions, and changing it needs those sessions relaunched. Switching a seat profile changes only what `tillr-drain` dispatches on later passes; it writes nothing under the harnesses' own configuration directories.
- **Never a partial overlay.** Every profile maps every seat. A switch replaces the whole routing table at once, so no unmentioned seat keeps running the earlier profile's backend.

## 3. Where Named Profiles Live and How They Are Checked

### 3.1 One Canonical Seat Catalog (`config/tillr/seats.json`)

Which seats exist, which are read-only and how each is described in a worker's brief are properties of the repository's workflows, not of a provider or a person. They are declared once, in the operated repository's `config/tillr/seats.json` (`D-DSP1`):

```json
{
  "read_only_seats": ["scout", "classify", "compliance", "test-run", "triage"],
  "seat_purposes": {
    "design": "…",
    "plan": "…",
    "build": "…",
    "edit": "…",
    "test-write": "…",
    "test-run": "…",
    "docs": "…",
    "review": "…",
    "verify": "…",
    "tricky": "…",
    "scout": "…",
    "classify": "…",
    "compliance": "…",
    "triage": "…",
    "mechanic": "…"
  }
}
```

The purposes are the sentences the policy files carry today. When the loader reads a policy for a repository that has a catalog, it takes `read_only_seats` and `seat_purposes` from the catalog, ignores the same blocks in the policy file, and requires the file's `seats` table to map **every** key of `seat_purposes`. A profile may map a seat the repository does not declare; the extra row is unused there and `tillr drain profile show` says so, which lets one person's profile serve several repositories whose catalogs differ. For a repository with no catalog, the policy file carries both blocks inline, as every policy file does today, so a policy written before this design keeps loading (`D-DSP1`).

### 3.2 Per-User Profile Directory (`~/.config/tillr/backend-policy.<name>.json`)

Profiles live in the person's own tillr configuration directory, outside every repository (`D-DSP10`, the owner's ruling; the directory lookup and file naming below are the designer's decisions in `D-DSP12` and `D-DSP18` from an operator request, which the owner may overturn). The directory is the first of these that applies:

1. **`$TILLR_CONFIG_DIR`**, when set and not empty. It must be absolute; a relative value is refused at startup, the way `TILLR_INSTALL_ROOT` is today (`ResolvePolicyAdapter`).
2. **`$XDG_CONFIG_HOME/tillr`**, when `XDG_CONFIG_HOME` is set to an absolute path.
3. **`$HOME/.config/tillr`**, on every operating system. A dotfiles repository and a pack both address a home-relative path, so the path does not vary by platform.

Inside it:

```text
~/.config/tillr/
  backend-policy.<name>.json   one seat profile per file
  drain.json                   optional: { "profile": "<name>" }, this person's default
```

`<name>` matches `[a-z0-9][a-z0-9_-]*` (non-empty lowercase ASCII letters, digits, hyphens and underscores, starting with a letter or digit, with no dots or path separators so `backend-policy.json` is not a named profile and path traversal is refused). Any other file in the directory is ignored when scanning for profile names (`list` reports malformed `backend-policy.*.json` filenames as ignored, never loaded). One file per profile lets a pack, a dotfiles diff and a hand edit each address one profile, matching the `backend-policy.<name>.json` convention operators already stage in `~/.config/tillr/` (`D-DSP18`). Tillr only reads this directory: it creates nothing in it, writes no lock or cache beside the files, and follows a symbolic link, so a read-only mount and a linked dotfile both work. Which profile a drain runs is stored elsewhere ([§4.1](#41-slotting-into-drain_runtime_config-rather-than-beside-it)).

A profile file has the policy file's structure and two optional metadata fields:

- `summary` *(optional, string)*: one line naming the harness and the model tiers, shown by `list` and by the observatory (`about` serves as the fallback summary when `summary` is omitted, so existing `backend-policy.<name>.json` files load unchanged without adding `summary`; `D-DSP2`, revised by `D-DSP18`).
- `hold` *(optional, `{ "reason": string, "depends_on": [string] }`)*: marks the profile **defined and held** (`D-DSP3`). A held profile still passes every structural, adapter, read-only, escalation and full-seat check whenever it is listed or shown. `tillr drain profile use <name>` and `tillr-drain loop --profile <name>` refuse it until its owner removes `hold` from the file.

A profile names each adapter by its built-in name (`run-pi`, `run-claude`, `run-agy` or `run-muse`), which `ResolvePolicyAdapter` resolves against the tillr installation, so the same file works on the host, in a jail and for any repository. A repository-relative adapter path still resolves against the operated repository's root (`resolveAdapterPath`) and so works only where that repository holds the adapter.

No gate reaches a per-user file, so a profile is validated in full at the moments tillr reads it (`D-DSP2`): when `tillr drain profile list`, `show` or `use` runs, when the loop starts, and at each pass for the profile in force. The repository's tests check the example file instead ([§3.4](#34-the-repositorys-example-file-and-what-a-fresh-clone-can-do-with-it)).

The baseline concurrency caps of [the live drain configuration](./tillr-live-drain-config.md#42-concurrency-limits-per-backend-per-seat-and-per-kind-of-work) (`backend_caps`, `seat_caps`, `work_caps`) may appear in a profile file, so a provider's ceilings travel with the profile they protect.

### 3.3 How a Profile Reaches a Machine: A Personal Pack or By Hand

The owner ruled that profiles need "a way to ship profiles from a personal pack into jails or with manual staging somewhere for other setups" (`D-DSP11`). Both paths end at the same directory, and tillr cannot tell them apart. What each needs from tillr is the designer's reading (`D-DSP13`).

**By a personal yolo pack.** A person's own pack, selected in their user-scope yolo configuration, carries the files and declares one contribution:

```json
{ "kind": "files", "from": "tillr", "into": ".config/tillr" }
```

with `tillr/backend-policy.<name>.json`, and optionally `tillr/drain.json`, in the pack. A pack selected at user scope applies to every workspace that person launches, so it reaches the jail that runs this repository's own loop the same way it reaches any other, and nothing in this repository names it. The tillr pack this repository ships (`yolo-packs/tillr`) delivers the programs and carries no profile.

Measured in this repository's jail on 2026-11-25 (yolo 0.19.0+237): `yolo pack --help` describes a `files` entry as "own a file tree, bind-mounted :ro in the jail"; a selected pack that declares `"into": ".config/tok-stats/config.json"` produced that file under `~/.config/tok-stats/`, readable by the jail's user; and the jail's storage listing gives `~/.config` as a per-workspace directory, so nothing placed there by hand in one jail appears in another. The same help text says a `files` entry is also placed at the host; whether the host copy is a link or a regular file was not measured, and tillr does not depend on it.

What the pack path needs from tillr:

- **A home-relative default path**, because a pack's `into` is relative to the home directory and the host's and the jail's home directories differ. `$HOME/.config/tillr` is one. `TILLR_CONFIG_DIR` is not needed by a pack and stays available to a test or an unusual setup.
- **Read-only use of the directory**, as [§3.2](#32-per-user-profile-directory-configtillrbackend-policynamejson) rules. A read-only mount is the reason the selection cannot be a file beside the profiles.
- **No absolute path inside a profile.** Built-in adapter names give that.
- **The selection stored by name, not by path.** A workspace's store is shared between the host and its jail, and the same profile sits at a different absolute path in each.
- **A reload that reads content, not a change notice.** `refreshPolicy` already hashes the file at each pass, so a pack update is taken at the next pass after the files change, whenever yolo applies it.
- Delivering the profile files themselves needs nothing else from tillr; separately, an operator's jail configuration may set `TILLR_DRAIN_PROFILE=<name>` (or other `TILLR_DRAIN_<OPTION>` start defaults, [§4.4](#44-uniform-environment-and-tillrtoml-start-defaults-for-tillr-drain-loop); `D-DSP19`) so an unflagged `tillr-drain loop` uses that profile whenever `.tillr.toml` sets neither `[drain] policy` nor `[drain] profile`.

**By hand.** A setup without yolo creates the directory and puts files in it, by copying, by a dotfiles manager, or by a link:

```sh
mkdir -p ~/.config/tillr
cp config/tillr/backend-policy.json ~/.config/tillr/backend-policy.mine.json
# edit backend-policy.mine.json: remove "example", put in models your credentials reach, optionally add a "summary"
tillr drain loop --profile mine --check
```

This path needs nothing from tillr beyond the lookup itself. Tillr asks nothing of the files' owner or mode beyond being readable, and `tillr drain profile list` prints the directory it read and how it arrived at it, so a person who put files in the wrong place sees that at once. A jail whose pack delivers `.config/tillr` has that directory read-only, so in such a jail the pack is the way to add a profile.

### 3.4 The Repository's Example File and What a Fresh Clone Can Do With It

`config/tillr/backend-policy.json` stays where it is, and its role is the specimen: a complete, valid policy with placeholder model names that shows every field and every adapter's row. It gains one field, `"example": true` (`D-DSP14`, the designer's), which makes its role a fact the loader can read instead of a sentence in its `about` text.

- **The repository's tests load it** with the real loader, so the specimen cannot fall behind the schema.
- **A fresh clone copies it** into the per-user directory as a first profile, as [§3.3](#33-how-a-profile-reaches-a-machine-a-personal-pack-or-by-hand) shows.
- **A read-only face accepts it when it is named.** `tillr drain why --policy config/tillr/backend-policy.json` plans against it and dispatches nothing, so a newcomer can see what the loop would do with a queue before choosing a model.
- **Nothing that dispatches runs on it.** The loop and the recovery command refuse a policy marked `example`, whether it was found by the lookup or named with `--policy`, and say that it is an example. A fresh clone with no per-user profile therefore gets the refusal of [§4.3](#43-what-the-loop-says-at-startup-and-when-it-refuses), which names the copy command, not a loop whose every run fails at its provider.

A repository that wants one policy for everyone who operates it may track a real one at the same path, without the `example` field. The lookup takes it last ([§4.1](#41-slotting-into-drain_runtime_config-rather-than-beside-it)).

## 4. Listing, Showing, and Selecting Profiles Inside Live Drain Config

### 4.1 Slotting Into `drain_runtime_config` Rather Than Beside It

[The live drain configuration](./tillr-live-drain-config.md#51-canonical-storage-in-tillrstatedb) (`D-LD6`) makes the table `drain_runtime_config` in `.tillr/state.db`, with its `drain.config-changed` events, the one store of runtime configuration across passes, restarts and relaunches by `tillr-keep`. That design sketches a path-only `policy_path` key, which is not built. Named profiles take that slot under the key `seat_profile` (`D-DSP4`):

```json
{ "profile": "copilot-gemini" }
```

The row holds the name (or an ordered `"profiles"` list under [quota profile switching](../reference/tillr-quota-profile-switching.md#1-ordered-profile-list-and-start-default-precedence)) and no path: the loader resolves each name in the per-user directory of the process that reads it, at startup and at every pass, because one workspace's store is read from the host and from its jail and the directory's absolute path differs between them. A file selected by path is stored in the same row as `{"profile": "", "path": "<resolved path>"}`. One key owns the selection, so a name and a path cannot disagree.

The loop and the recovery command share one resolver, and it walks the rungs below from highest to lowest, taking the first rung that names a policy (`D-DSP15`, the designer's, amended by `D-DSP18` and `D-DSP19` from operator requests and extended to ordered lists by [`D-QPS1`](../reference/tillr-quota-profile-switching.md#D-QPS1), which the owner may overturn). Within any single rung that offers both a file path (`policy`) and a profile name or list (`profile` / `profiles`), `policy` wins over `profile` / `profiles` without consulting `<config-dir>`; across rungs, any setting on a higher rung overrides every spelling on every lower rung:

1. **Command-line option on a fresh `tillr-drain loop` start** (source `option`, when `TILLR_RESTART_REQUEST` is unset and `--check` is false). `--policy <path>` names any policy file and wins over `--profile <name>` / `--profiles <name,...>` when both are given (`D-DSP18`); otherwise `--profiles <name,...>` (`40a6ef03fa9c`) or `--profile <name>` (`e1590b4ecd38`) selects `<config-dir>/backend-policy.<name>.json` (passing both `--profile` and `--profiles` exits 2). An explicit CLI flag on a fresh start also updates `seat_profile` in `drain_runtime_config` (`b37fa208`, matching [`D-LD10`](./tillr-live-drain-config.md#54-startup-lane-count-reporting-and-fresh-start-flag-replacement)), whereas on an in-place `exec` restart (`TILLR_RESTART_REQUEST` set) rung 2 outranks the inherited boot `argv` so a live `tillr drain profile use` survives binary rolls (`D-DSP19`).
2. **The `seat_profile` row written by an operator** (source `operator`, built in `b37fa208`). `tillr drain profile use` writes it; it survives `tillr-drain restart`, `tillr-keep` crash relaunches, and unflagged starts until replaced by a fresh-start CLI option or cleared by `tillr drain config --reset`. Standing defaults in `.tillr.toml` and `TILLR_DRAIN_*` never overwrite `seat_profile`.
3. **Workspace `.tillr.toml`** (source `.tillr.toml`, built in `e1590b4ecd38`, `d8d8fa65f79e`, and `40a6ef03fa9c`). Optional `[drain] policy = "<path>"` (`Settings.Drain.Policy`, validated as a clean repository-relative file path outside `.git` and resolved against `<root>` via `filepath.Join(root, filepath.FromSlash(path))` rather than `os.Getwd()` or a machine-only absolute path; wins over `[drain] profile` / `[drain] profiles`), else optional `[drain] profiles = ["<name>", ...]` or `[drain] profile = "<name>"` (`Settings.Drain.Profile`, validated against `[a-z0-9][a-z0-9_-]*` and selecting `<config-dir>/backend-policy.<name>.json`; `D-DSP18`, `D-DSP19`).
4. **Environment variable** (source `environment variable`, built in `d8d8fa65f79e` and `40a6ef03fa9c`). `TILLR_DRAIN_POLICY` (checked with `os.LookupEnv`, winning over `TILLR_DRAIN_PROFILE` / `TILLR_DRAIN_PROFILES` when set), else `TILLR_DRAIN_PROFILES` or `TILLR_DRAIN_PROFILE` (selecting `<config-dir>/backend-policy.<name>.json`; `D-DSP19`). Both accept machine-local paths or per-user profile names supplied by a jail's environment settings.
5. **The person's default** (source `user-default`, built in `44e4f274`). The `profile` (or `profiles`) key of `drain.json` in the per-user directory.
6. **The only ready profile** (source `sole-profile`, built in `44e4f274`). When the per-user directory holds exactly one `backend-policy.<name>.json` that is valid and not held, it is taken, so a first profile placed by hand needs no second file. With two or more ready, none is taken unasked.
7. **Built-in default — the repository's own file** (source `built-in default` / `repository`). `<root>/config/tillr/backend-policy.json`, when it exists and is not marked `example` (`44e4f274`).

Two rules govern the walk. A rung that names nothing (no CLI flag, no stored row, no `.tillr.toml` key, no set environment variable, no file) is skipped. A rung that is selected and names something unusable (an empty or invalid value in an active `TILLR_DRAIN_POLICY` or `TILLR_DRAIN_PROFILE` variable, an invalid profile name, a missing policy or `backend-policy.<name>.json` file, or an invalid, held or example policy) **refuses** with exit 2; the resolver never skips it to fall back to a lower rung, and for an environment variable the refusal names both the variable and its value (`D-DSP19`). When `--profile <name>`, `[drain] profile` or `TILLR_DRAIN_PROFILE` names a valid `<name>` whose `backend-policy.<name>.json` file is absent from the resolved per-user directory, startup (and `--check`) refuses with exit 2, naming `<name>` (and `TILLR_DRAIN_PROFILE` when from the environment), the directory searched, and the sorted list of `<name>` values whose `backend-policy.<name>.json` files exist there (or stating that none exist; `D-DSP18`, `D-DSP19`). Conversely, when a higher rung overrides a lower rung (for example `--policy` or `--profile` overriding `.tillr.toml` or `TILLR_DRAIN_*`), the overridden lower rung is not consulted.

No default profile name is compiled into the code. In `.tillr.toml`, `[drain] profile = "<name>"` tracks no policy file or model id (keeping profile files in the operator's per-user directory under `D-DSP10`), while `[drain] policy = "<path>"` lets a workspace that tracks a shared policy file (`D-DSP14`) point at it with a portable `<root>`-relative path (`D-DSP19`). This repository's `.tillr.toml` sets neither key and tracks no personal profile (`D-DSP10`).

### 4.2 Operator Command Surface (`tillr drain profile`)

`tillr drain profile` takes the place of the `tillr drain policy set <path>` face that [the live drain configuration](./tillr-live-drain-config.md#41-live-seat-to-backend-and-model-routing) sketches, and `tillr drain policy [--json]` stays as the reader of the accepted policy snapshot (`D-DSP4`):

```text
tillr drain profile                         # same as 'list'
tillr drain profile list [--json]           # the directory read, then every profile: active, ready, held or invalid, and its summary
tillr drain profile show [<name>] [--json]  # the active profile, or <name> even if held, in full
tillr drain profile use <name> [<name>...]  # validate, refuse if held, switch in state.db
tillr drain profile use --file <path>       # a policy file outside the per-user directory
```

```text
profiles in /home/agent/.config/tillr (from $HOME)
  NAME             STATE    SUMMARY
* copilot-gemini   active   pi on GitHub Copilot: one model for design and judgment, one for build, one for scout
  claude-sub       held     claude -p on the subscription: one model for design, two across the other seats
```

`tillr drain profile use claude-sub` while `hold` is present exits 2, prints `hold.reason` and `hold.depends_on`, writes nothing to the store and leaves a running drain untouched:

```text
tillr drain profile use: profile "claude-sub" is held and cannot be selected:
  reason: Held until the Claude backend is proven and the owner asks to switch.
active profile remains: copilot-gemini
```

`tillr drain profile use <name>` on a ready profile loads the catalog and the profile, runs the full policy validation, checks that the adapter programs exist, and in one write transaction upserts the `seat_profile` row and appends `drain.config-changed`. It works whether the loop is running or stopped, and prints the old and new names and whether a running loop will pick the switch up on its next pass.

`tillr drain config [--json]` and `tillr drain config --reset`, from [the live drain configuration](./tillr-live-drain-config.md#53-how-an-operator-reads-the-current-value), show and clear `seat_profile` beside the lane count and the caps.

### 4.3 What the Loop Says at Startup and When It Refuses

In Slice 1 (`D-DSP18`, from an operator request), when `--profile <name>` or `[drain] profile` selects a `<name>` with no `backend-policy.<name>.json` in the per-user configuration directory, `tillr-drain loop` (and `--check`) exits 2 naming `<name>`, the directory searched, and the sorted profile names that exist there (or stating that none exist when the directory is missing or contains no `backend-policy.<name>.json` files).

The loop also prints a startup line on standard error beside the repository settings and gate policy lines (`StartupLine`, built in `44e4f274`, `D-DSP16`, the designer's), naming the file it took, the profile's name when it has one, the rung that chose it, and the rungs above that named nothing:

```text
tillr-drain loop: backend policy: profile "copilot-gemini" (/home/agent/.config/tillr/backend-policy.copilot-gemini.json)
  chosen by: the person's default, /home/agent/.config/tillr/drain.json
  skipped:   no CLI option; no stored selection; no [drain] policy or [drain] profile; no TILLR_DRAIN_POLICY or TILLR_DRAIN_PROFILE
```

The same facts go into the policy snapshot ([§6](#6-how-the-operator-and-owner-see-which-profile-is-active)), so they can be read back after the terminal is gone. `tillr-drain loop --check` runs the resolver and prints the line without starting a pass.

When no rung yields a usable policy (`44e4f274`), the loop does not start. It exits 2 with every rung, what the rung found and why that was not taken, then the ways out:

```text
tillr-drain loop: no usable backend policy. Looked, in order:
  1. command-line option (--policy / --profile):             not given
  2. stored selection (seat_profile):                        none
  3. .tillr.toml ([drain] policy / [drain] profile):         not set
  4. environment (TILLR_DRAIN_POLICY / TILLR_DRAIN_PROFILE): unset
  5. the person's default:                                   /home/agent/.config/tillr/drain.json: no such file
  6. per-user profiles:                                      /home/agent/.config/tillr (from $HOME; TILLR_CONFIG_DIR and XDG_CONFIG_HOME unset)
       bedrock     ready
       openrouter  ready
       claude-sub  held: Held until the Claude backend is proven and the owner asks to switch.
       scratch     invalid: seats: no backend named "pi-large"
     2 ready, so none is taken unasked
  7. built-in default (the repository's file):               /workspace/config/tillr/backend-policy.json: an example ("example": true)
To start: pass --profile <name> or --policy <path>, set [drain] profile or [drain] policy in .tillr.toml,
set TILLR_DRAIN_PROFILE or TILLR_DRAIN_POLICY, run 'tillr drain profile use <name>',
or copy the example to /home/agent/.config/tillr/backend-policy.<name>.json and put in your models.
```

A refusal caused by a rung that named something unusable prints the same list, with that rung marked as the one that stopped the walk and the rungs below it shown as not consulted. A per-user directory that does not exist is reported as such with its path; it is not an error on its own.

### 4.4 Uniform Environment and `.tillr.toml` Start Defaults for `tillr-drain loop`

*Designer's decision (`D-DSP19`, paired with [`D-LD11`](./tillr-live-drain-config.md#55-uniform-environment-and-tillrtoml-start-defaults) in the live drain configuration, from an operator request; not an owner ruling — the owner may overturn it).*

So an operator can configure standing loop defaults once in their jail's environment settings while still letting a workspace's `.tillr.toml`, a saved scale target, or a command-line option override them:

1. **One mechanical naming rule, no per-option special case:** Every included `tillr-drain loop` CLI option `--<option>` maps to:
   - **Environment variable:** `TILLR_DRAIN_<UPPER_SNAKE>`, replacing `-` with `_`, uppercasing ASCII letters, and prefixing `TILLR_DRAIN_` (for example, `--policy` -> `TILLR_DRAIN_POLICY`, `--profile` -> `TILLR_DRAIN_PROFILE`, `--lanes` -> `TILLR_DRAIN_LANES`, `--max-agents` -> `TILLR_DRAIN_MAX_AGENTS`, `--backoff-base` -> `TILLR_DRAIN_BACKOFF_BASE`, `--no-notify` -> `TILLR_DRAIN_NO_NOTIFY`, `--run-bin` -> `TILLR_DRAIN_RUN_BIN`, keeping `TILLR_DRAIN_RUN_BIN` distinct from the per-run `TILLR_RUN_BIN` worker variable). Presence is tested with `os.LookupEnv` so an explicitly empty `TILLR_DRAIN_REPLAY=""` or `TILLR_DRAIN_ROLLING=""` disables acquittal or the rolling tier just as `--replay ""` or `--rolling ""` does, whereas an empty string in an active variable whose option forbids empty values (`TILLR_DRAIN_POLICY=""`, `TILLR_DRAIN_PROFILE=""`, `TILLR_DRAIN_LANES=""`, and numeric, boolean or duration variables) refuses startup with exit 2.
   - **`.tillr.toml` key:** `[drain] <snake_case>`, replacing `-` with `_` under `[drain]` (`Settings.Drain` in [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go), appended to `StartupLine()` when set). Existing `[drain] profile` (`e1590b4ecd38`) already matches `--profile` under this exact rule (the filed request's note that `.tillr.toml` had no key for the seat profile predated `e1590b4ecd38`).
2. **Excluded options (four in total) and included options (twenty-five):**
   - **Excluded because they are one-shot modes, test injection, or repository-selection inputs rather than standing defaults:** `--check` (validation-only exit), `--migrate-owner-questions` (one-shot migration exit), `--now` (injected RFC 3339 test clock), and `--root` (names which checkout `<root>/.tillr.toml` is read from, and is owned per checkout by `tillr-drain keep`).
   - **Included (`25` options):** `--exit-when-drained`, `--store`, `--max-agents`, `--lanes`, `--worktree-count`, `--worktree-disk-budget`, `--max-concurrent-triage`, `--lane-root`, `--backoff-base`, `--fallback-poll`, `--no-notify`, `--policy`, `--profile`, `--run-bin`, `--item-bin`, `--brief-template`, `--gate`, `--land`, `--verdict`, `--replay`, `--heavy-gate`, `--rolling`, `--fixer-gate`, `--questions-cmd`, and `--questions-index`.
3. **Fit with existing `.tillr.toml` keys and aliases:**
   - `[lanes] express` stays in `[lanes]`: `tillr-drain loop` has no `--express` CLI flag today, while ordinary running-agent capacity uses `[drain] max_agents` / `[drain] lanes`.
   - `max-agents` and `lanes` remain aliases at every rung: setting both at the same rung (`--max-agents` and `--lanes`, `[drain] max_agents` and `[drain] lanes`, or `TILLR_DRAIN_MAX_AGENTS` and `TILLR_DRAIN_LANES`) to **different** values refuses with exit 2 naming both; a higher rung overrides both spellings at lower rungs.
   - Existing `[brief] template`, `[worktrees] max_count`, and `[worktrees] disk_budget_bytes` remain accepted aliases at the `.tillr.toml` rung beside `[drain] brief_template`, `[drain] worktree_count`, and `[drain] worktree_disk_budget` (so existing `.tillr.toml` files keep overriding `TILLR_DRAIN_*`); setting both spellings in `.tillr.toml` to different values refuses in `settings.Read` naming both keys.
4. **Relative paths in `.tillr.toml`:** Because `.tillr.toml` is tracked repository content and must not require a path that exists only on one machine, path-valued `[drain]` keys in `.tillr.toml` (`policy`, `brief_template`, `store`, and `questions_index` as clean repository-relative file paths via `validRepoFilePath`; `lane_root` as a clean repository-relative directory path via `cleanChecksDir`) forbid machine-specific absolute paths, `..` traversal, and `.git` paths, and resolve **relative to `<root>`** (`filepath.Join(root, filepath.FromSlash(value))`), never `os.Getwd()`. CLI flags and `TILLR_DRAIN_*` environment variables accept both absolute and caller-relative paths.
5. **Precedence, strict refusal, reporting, and keeper passthrough:**
   - **Precedence (highest first on a fresh start):** command-line option, then saved runtime target in `drain_runtime_config` where the option has one (`ordinary_lanes` today; `seat_profile` in Slice 6; on an in-place `exec` restart with `TILLR_RESTART_REQUEST` set, `drain_runtime_config` outranks inherited boot `argv` per [`D-LD10`](./tillr-live-drain-config.md#54-startup-lane-count-reporting-and-fresh-start-flag-replacement)), then `.tillr.toml`, then `TILLR_DRAIN_<OPTION>` environment variable, then built-in default.
   - **Never skipped on invalid value:** Any active `TILLR_DRAIN_<OPTION>` value that the option refuses exits 2 naming the variable and the raw value.
   - **Visibility:** On startup, `tillr-drain loop` prints a start-options line on standard error showing each effective start value and its source (`option`, `saved scale target`, `.tillr.toml`, `environment variable` `TILLR_DRAIN_<OPTION>`, or `built-in default`) alongside `StartupLine()` and `loop: ordinary lanes: …`, and saves those resolved start options and the policy's source in `PolicyState` (`.tillr/loop/backend-policy.json`) so `tillr drain policy` (text and `--json`) prints each value in force and where it came from.
   - **Keeper and restart passthrough:** `tillr-drain keep` (`just tillr-keep`) and `tillr-drain keep --restart` (`just tillr-restart`) pass the environment (`TILLR_DRAIN_*`) through unchanged, synthesize no `--policy`, `--profile`, `--lanes` or `--max-agents` flag when none was explicitly given or recorded from an explicit CLI launch, and supply `LoopCommand`'s default `--gate`, `--land`, `--verdict` (and `--brief-template`) flags only when not already set in `extra`, `.tillr.toml` `[drain]`, or `TILLR_DRAIN_*`. Docs live in `tools/tillr-drain/README.md` beside the backend policy section.

## 5. Switching on a Running Drain: Pass Boundaries and Runs in Flight

### 5.1 Zero-Restart Reload at the Next Pass Boundary

A switch never needs `tillr-drain loop` or `tillr-keep` restarted (`D-DSP5`):

1. `tillr drain profile use <name>` commits `seat_profile` and appends `drain.config-changed`.
2. The loop's store trigger (`waitForTrigger`) wakes an idle loop, or the loop sees the event when its current pass ends.
3. At the top of the pass, `refreshPolicy` reads the effective `seat_profile`, resolves the name in the per-user directory, loads and validates the profile, replaces the policy in memory, and writes the accepted snapshot to `.tillr/loop/backend-policy.json` and a line to `.tillr/loop/backend-policy-changes.jsonl`. It resets the share epoch (`D-LD7` of [the live drain configuration](./tillr-live-drain-config.md#41-live-seat-to-backend-and-model-routing)) of any seat whose proportional shares changed.
4. If the active profile's file is later edited into an invalid state, or removed (a pack that no longer ships it), `refreshPolicy` keeps the accepted policy running, records the refusal and the file's hash in the snapshot, and the `backend-policy` row that needs a person appears. No run in flight is dropped.

### 5.2 Exact Behavior of Work and Sessions in Flight

No process is killed and no harness transcript is handed to another harness (`D-DSP6`, built across `67086b705273`, `ee4d4c67f8fb` and `8ee8f09ce437`, and amended for interrupted runs by [`D-DSP20`](#D-DSP20) from an operator request):

| State when `profile use` or a restart changes the policy | After the switch | How |
| :--- | :--- | :--- |
| **A running worker, scout, judge, gate or landing** | Finishes on the backend, model and effort it started with, and gates and lands as usual. | A dispatched request does not change once `tillr-run` has it; `refreshPolicy` changes only later planning. |
| **A workflow with several nodes in flight** | Running nodes finish on the old profile; a node not yet claimed resolves its seat against the **new** profile when it is claimed. | A workflow graph stores seat names, never backend names, and every profile maps every seat. |
| **A warm worker session after a gate, fence or landing returns** | A **fresh** session starts on the new profile's backend in the same lane, on the retained candidate commit; an earlier candidate landing-conflict repair keeps its recorded backend while that row stays in `Backends` so its warm session can finish. | `workerSessionReason` ([`worker_session.go`](../../tools/tillr-drain/drain/worker_session.go)) compares backend and route with the new request and records `seat-changed`; `ResolveStepBackend` ([`backend_move.go`](../../tools/tillr-drain/internal/policy/backend_move.go)) preserves `fix.Backend` in [`conflict.go`](../../tools/tillr-drain/drain/conflict.go) while the row exists in `Backends`. |
| **A warm designer session at a document** | The document's worktree is kept, the old transcript binding is retired with `seat-changed`, and a fresh designer session opens on the new `design` backend. | `chooseDesigner` ([`designer.go`](../../tools/tillr-drain/drain/designer.go)) compares backend and model before it resumes, keeping warm transcripts per `(document, backend, route)` (`67086b705273`). |
| **An item's earlier seat escalation** (`drain.seat-escalated`, historical) | Scoped to the profile it happened under; under the new profile the item starts at that profile's first backend for the seat. | `SeatEscalation` and `EscalatedBackend` ([`seat_escalation.go`](../../tools/tillr-drain/internal/policy/seat_escalation.go)) record and match the profile name (`67086b705273`); automatic seat escalation was removed in `3ec96100` (`CheckEscalate` refuses non-empty `escalate` entries) while `SeatEscalatedKind` stays registered so historical store events remain readable. |
| **A run paused on quota** | If the paused backend is absent from the new profile, or shut and no longer allowed for that seat, the run continues on the new profile's open backend for the seat in a fresh session, keeping the lane's uncommitted files. | `resumeQuotaRun` ([`quota_continue.go`](../../tools/tillr-drain/drain/quota_continue.go)) moves the paused run to its seat's backend in the switched-to profile (`ee4d4c67f8fb`, `8ee8f09ce437`). |
| **An interrupted run that resumes its recorded session** | Continues on the **recorded backend** (`d.RunRequest.Backend` / `rec.Backend`), even when that backend row is no longer mapped to the seat (`D-DSP20`). | `pendingDecision` ([`pass.go`](../../tools/tillr-drain/drain/pass.go)) plans `ActionSettle` on the unexamined claim and `runContinuation` ([`loop.go`](../../tools/tillr-drain/drain/loop.go)) reopens the staged transcript (`Resume: true`, `FreshSession: false`); only if the row was deleted from `Backends` can the transcript not reopen. |
| **An interrupted run restarted from preserved work in a new session** | Treated as a **new attempt for routing** (`D-DSP20`): keeps the recorded backend while the policy still maps the seat to it (`SeatAllowsBackend`), and moves to the **seat's current backend** (`drain.backend-moved`) whenever the seat no longer maps to it — even when the old backend row stays open and unmapped in `Backends` for candidate repairs. | `ResolveInterruptedBackend` ([`backend_move.go`](../../tools/tillr-drain/internal/policy/backend_move.go)), called by [`plan.go`](../../tools/tillr-drain/drain/plan.go) and [`pass.go`](../../tools/tillr-drain/drain/pass.go) (`sp7`). |

#### Interrupted runs: same-session continuation versus fresh-session restart (`D-DSP20`)

*From an operator request; the designer's decision, not an owner ruling (the owner may overturn it). Settles routing across both outcomes of open [`OQ-FB8`](./tillr-fallback-inventory.md#OQ-FB8) without closing or guessing [`OQ-FB8`](./tillr-fallback-inventory.md#OQ-FB8).*

An operator who switches profiles across a restart may keep the old profile's backend rows in `Backends`, unmapped to any seat, so earlier candidates can finish landing-conflict repairs on their warm sessions ([`conflict.go`](../../tools/tillr-drain/drain/conflict.go) calls `ResolveStepBackend`). On `HEAD` (`8c0bd2ac8c26`), `attemptForInterruption` in [`plan.go`](../../tools/tillr-drain/drain/plan.go) and `WorkflowRestart` in [`pass.go`](../../tools/tillr-drain/drain/pass.go) also call `ResolveStepBackend`, which moves `prevBackend` only when it is absent from `Backends` or is shut and disallowed for the seat — so keeping an unmapped, open backend row leaves orphaned runs restarting on the old backend instead of the seat's current backend.

Only a run that resumes its recorded session needs the recorded backend; a run restarted from preserved work in a new session has no transcript to protect and is a new attempt for routing (while still keeping its ordinal `Attempt` counter unchanged and uncounted as a failure under [`D-JL21`](../reference/tillr-judge-and-lifecycle.md#decision-ledger)). The planner tells the two apart purely from recorded store facts:

1. **Resuming its recorded session (restarts on the recorded backend):**
   - **Recorded facts:** The store holds an unexamined pending claim (`drain.started` with no `drain.examined`), and either:
     - the run's terminal row in `runs` has `state = 'paused'` (`EndRestart` from a graceful roll pause, including an orphaned `run.resume` reclaimed to its prior pause by `ReclaimOrphanedResume` in [`orphan.go`](../../tools/tillr-drain/internal/procguard/orphan.go), row `S15` of [`tillr-fallback-inventory.md` §3](./tillr-fallback-inventory.md#3-the-inventory), without an active `drain.quota-paused` on a shut unmapped backend), or
     - `drain.orphaned` carries `resume_after_restart: true` (row `S16` of [`tillr-fallback-inventory.md` §3](./tillr-fallback-inventory.md#3-the-inventory), written by `ReapDeadLoopRuns` in [`orphan.go`](../../tools/tillr-drain/internal/procguard/orphan.go) only when `FailedSessionConfirmation` confirms the worktree, non-empty `<run>.log`, `brief.md`, and matching staged `session-id`, while [`OQ-FB8`](./tillr-fallback-inventory.md#OQ-FB8) remains open for the owner; when confirmation fails on a prior-loop session — or if the owner chooses [`OQ-FB8`](./tillr-fallback-inventory.md#OQ-FB8) Option B — `drain.orphaned` carries `run_lost != ""` and `pendingDecision` holds as `run-lost` without dispatching on either backend).
   - **Routing:** `pendingDecision` ([`pass.go`](../../tools/tillr-drain/drain/pass.go)) plans `ActionSettle` on the existing claim rather than entering whole-item planning or `WorkflowRestart`, and settlement invokes `runContinuation` ([`loop.go`](../../tools/tillr-drain/drain/loop.go), `Resume: true`, `FreshSession: false`) on `d.RunRequest.Backend` / `rec.Backend` as long as that backend row remains in `Backends`.
2. **Restarting from preserved work in a new session (new attempt for routing; takes the seat's current backend when the seat no longer maps to the recorded one):**
   - **Recorded facts:** No recorded session is being resumed (`Resume: false`, `SessionTurn: false`):
     - *Whole-item interrupted run ([`plan.go`](../../tools/tillr-drain/drain/plan.go)):* Examination closed the earlier claim (`drain.examined`, saving uncommitted work under `refs/tillr/preserved/<run-id>`), and `ReadInterruptedRuns` ([`backend_outcomes.go`](../../tools/tillr-drain/internal/policy/backend_outcomes.go)) classifies the item's latest `runs` row as `AttemptInterrupted` (`end_cause = 'signal'` from `tillr drain stop --end-runs`, or a `drain.orphaned` event with no later `run.resume`).
     - *Workflow or parallel interrupted node ([`pass.go`](../../tools/tillr-drain/drain/pass.go)):* Either `restartInterruptedNode` ([`workflow_failover.go`](../../tools/tillr-drain/drain/workflow_failover.go)) or `parallelInterrupted` ([`parallel_failover.go`](../../tools/tillr-drain/drain/parallel_failover.go)) recorded a ready `drain.node-advanced` replacement on `end_cause = 'signal'`, or `pendingDecision` saw `drain.orphaned` with `resume_after_restart: false` and `run_lost == ""` (and no `state = 'paused'` or `exit_code = 0` terminal row) and promoted the node or `restartParallel` group to a ready `WorkflowRestart` with `InfrastructureFrom == ""` and `RepeatedCall == nil` (distinguishing it from `AttemptInfrastructure` and unread-footer node retries where `InfrastructureFrom != ""`, pinned by [`D-JL24`](../reference/tillr-judge-and-lifecycle.md#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27), and from `repeating-call` retries where `RepeatedCall != nil`).
   - **Routing (`ResolveInterruptedBackend` in [`backend_move.go`](../../tools/tillr-drain/internal/policy/backend_move.go)):** When `SeatAllowsBackend(policy, itemID, seat, prevBackend)` holds (`Overrides[itemID] == prevBackend`, `prevBackend` in `SeatList(seat)` when `seat != ""`, or `DefaultBackend == prevBackend` when `seat == ""`), the planner keeps `prevBackend` with `move == nil` and `SelectSeat = false` — preserving proportional-share draws within the same profile (row `X10` of [`tillr-fallback-inventory.md` §3](./tillr-fallback-inventory.md#3-the-inventory)) and holding on `prevBackend` if its window is shut ([`D-JL24`](../reference/tillr-judge-and-lifecycle.md#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27)). When `!SeatAllowsBackend(policy, itemID, seat, prevBackend)` — whether `prevBackend` was removed from `Backends` or kept open and unmapped in `Backends` — the planner resolves to `SeatCurrentBackend(policy, itemID, seat)` (holding if the seat has no backend, and otherwise checking `SeatMayStart` and enabling `SelectSeat` across the new seat's share list) and records `drain.backend-moved` (`FromBackend: prevBackend`, `ToBackend: chosen`, and `Reason: "profile-changed"` when `prevBackend` remains open in `Backends`, `ReasonBackendWindow` when `prevBackend` is shut, or `ReasonBackendMissing` when `prevBackend` is absent from `Backends`). Candidate landing-conflict repairs ([`conflict.go`](../../tools/tillr-drain/drain/conflict.go)), open-window quota pauses ([`quota_continue.go`](../../tools/tillr-drain/drain/quota_continue.go)), and `InfrastructureFrom != ""` retries keep `ResolveStepBackend`.
   - **Named planner test:** `TestInterruptedRunWithoutResumableSessionMovesToSeatCurrentBackendWhenOldBackendKeptUnmapped` in [`backend_move_test.go`](../../tools/tillr-drain/drain/backend_move_test.go) verifies that with a policy keeping the old backend row open in `Backends` (unmapped to the seat) while mapping the seat elsewhere, an interrupted run with no resumable session dispatches in a fresh session on the seat's current backend and records a `drain.backend-moved` event (`FromBackend` to `ToBackend`, `Reason: "profile-changed"`), while a same-session continuation (`state = 'paused'` or `resume_after_restart: true`) stays on the recorded backend and an interrupted run whose seat still allows the recorded backend keeps its proportional-share draw.

Runtime cap overrides in `drain_runtime_config` carry across a switch once concurrency caps land: `seat_caps` and `work_caps` keep applying, and a `backend_caps` entry naming a backend the new profile lacks stays stored, inactive, and is reported by `tillr drain profile use` and `tillr drain config`.

## 6. How the Operator and Owner See Which Profile Is Active

The policy snapshot (`PolicyState`, `.tillr/loop/backend-policy.json`) gains `profile` and `source` (`b66f99ad3989`, `d8d8fa65f79e`), and every surface that reports the drain reads them (`D-DSP7`):

1. **`tillr view status`** adds `profile: <name>` (and ordered-list index when `profiles` has multiple entries, built in `b66f99ad3989`) to the drain's summary output, `profile: custom (<path>)` for a path-selected `--policy` file, and `[reload refused]` when the snapshot holds a refusal (`sp5`).
2. **`tillr drain profile` and `tillr drain profile show`** (built in `c926753e`) mark the active profile and print where the selection came from (`option`, `operator`, `.tillr.toml`, `environment variable`, `user-default`, `sole-profile` or `built-in default`), the accepted hash, the full routing table, the escalation order and any configured caps.
3. **`tillr drain config` and `tillr drain policy`** include `profile`, `path`, `source`, `hash`, `refusal`, and (on `tillr drain policy` and `PolicyState` under `D-DSP19`, built in `d8d8fa65f79e`) the effective loop start options and where each came from (`option`, `saved scale target`, `.tillr.toml`, `environment variable` or `built-in default`) in both text and `--json` outputs. `tillr-keep` reads `seat_profile` (`b37fa208`) alongside `ordinary_lanes` on a relaunch once `tillr drain config` and `keep` preservation land (`sp5`).
4. **The observatory header and the cards that need a person.** The view's snapshot endpoint (`/api/v1/snapshot`, `drain_summary.profile`) exposes `profile`, `profiles`, `profile_index`, `source`, `summary` and `refusal` (`profile`, `profiles`, `profile_index` and `source` built in `b66f99ad3989`; `summary` and `refusal` in `sp5`); `ObservatoryHeaderBar` (`ProfilePill`) shows the profile name beside the loop's state and lane counts, with the summary on opening it. When an edit to the active profile fails validation, the existing `backend-policy` row in [`waiting_policy.go`](../../tools/tillr-view/waiting_policy.go) names the profile (`sp5`).

## 7. The First Two Named Profiles

Both are the owner's own profiles and belong in the owner's own configuration, not in this repository (`D-DSP10`); this section records what they hold so the build can be checked against them. The repository's code and tests name neither.

**Owner direction (`D-DSP8`, 2026-11-19).** On 2026-11-19 the owner asked to define a Claude subscription assignment — *"as much work as possible to haiku and sonnet on the subscription plan"* with *"fable 5.2 on claude -p for the design seat"* — and *"hold that as a profile to switch to in the future"* without shifting workloads yet (*"don't shift workloads yet"*), while *"switch[ing] between these seat profiles easily and nam[ing] them."* Building this design does not change which backends the owner's drain runs: `copilot-gemini` is selected and `claude-sub` is defined and **held** (the exact slug names `copilot-gemini` and `claude-sub` are the designer's, which the owner may overturn). Selecting `claude-sub` needs the Claude backend proven and then the owner removing `hold` and running `tillr drain profile use claude-sub` (or listing it in `--profiles` under [quota profile switching](../reference/tillr-quota-profile-switching.md)).

### 7.1 `copilot-gemini` — Active Copilot Gemini Profile (Selected)

`backend-policy.copilot-gemini.json` carries the assignment of the owner's Copilot Gemini policy, without the `read_only_seats` and `seat_purposes` blocks once this repository has a catalog. Every row runs the adapter `run-pi` at effort `medium`. The default backend is `pi-build`, and `build` escalates from `pi-build` to `pi`.

| Seats | Backend | Model route |
| :--- | :--- | :--- |
| `design` | `pi-designer` | `github-copilot/gemini-4-carbon` |
| `plan`, `review`, `verify`, `tricky` | `pi` | `github-copilot/gemini-4-neon` |
| `build`, `edit`, `test-write`, `docs` | `pi-build` | `github-copilot/gemini-4-hydrogen` |
| `scout`, `classify`, `test-run`, `triage` (read-only) | `pi-scout` | `github-copilot/gemini-3.8-flash` |

### 7.2 `claude-sub` — Claude Subscription Profile (Defined and Held; NOT Selected)

`backend-policy.claude-sub.json` puts the strongest model of the Claude subscription on `design` alone and spreads every other seat across the two cheaper ones. The owner's earlier Claude policy (no longer tracked here), by contrast, runs every seat but `design` on one model. Every row runs the adapter `run-claude`, which [the Claude backend reference](../reference/tillr-claude-backend.md) describes. The profile carries:

```json
"hold": {
  "reason": "Held until the Claude backend is proven and the owner asks to switch.",
  "depends_on": ["<the item that proves the Claude backend>"]
}
```

The table assumes the leanings of [OQ-DSP1](#OQ-DSP1) and [OQ-DSP2](#OQ-DSP2):

| Seats | Backend | Model route | Effort |
| :--- | :--- | :--- | :--- |
| `design` | `claude-designer` | `fable` | `high` |
| `plan`, `review`, `verify`, `tricky`, `build` (and the default) | `claude-sonnet` | `sonnet` | `medium` |
| `edit`, `docs`, `test-write` | `claude-haiku`, escalating to `claude-sonnet` | `haiku` | `medium` |
| `scout`, `classify`, `test-run`, `triage` (read-only) | `claude-haiku` | `haiku` | `medium` |

## 8. Relation to the Per-Machine Backend-Policy Stopgap

[The convergence design](./tillr-convergence.md#35-a-seat-names-its-harness-and-the-harness-names-the-model) ([OQ-TC2](./tillr-convergence.md#OQ-TC2), a designer's decision) treats the policy files as a stopgap on the way to one tracked map from seat to harness in which tillr's files name no model, each harness's own profile on the machine choosing it. It rejects an untracked per-machine file. This design revises that target, takes the per-user file the owner's ruling of 2026-11-24 asks for (`D-DSP10`), and keeps the target's two invariants (`D-DSP9`).

**Why a model-free map is not the target.** A host's agent profile picks one default model for an interactive session. A drain routes fifteen seats across three model tiers inside one harness, and switches harness and tiers together, as one named unit, on one machine, without rewriting host configuration or relaunching a session. A named bundle of harness and model tiers is therefore a lasting control.

**What stays true.**

- **No model in code or in the repository.** The `tools/tillr*` programs and the adapters name no model, and the one tracked policy is an example with placeholders; every real model route is data in a person's profile.
- **No repeated seat definitions.** The catalog of [§3.1](#31-one-canonical-seat-catalog-configtillrseatsjson) removes the repeated blocks, which is the rule of [the convergence design](./tillr-convergence.md#21-a-derived-copy-is-checked-instead-of-derived).
- **A machine's selection stays out of tracked files.** A person's configuration holds the profiles; each workspace's untracked store holds which one its drain runs. Two machines with different credentials never change each other's selection by pulling.

Once the lookup of [§4.1](#41-slotting-into-drain_runtime_config-rather-than-beside-it) is built, [OQ-TC2](./tillr-convergence.md#OQ-TC2) names `D-DSP9` as the decision that replaces it.

## Open Questions

1. 💬 **OQ-DSP1: In the held Claude profile, should the bounded writing seats start on the cheapest model or the middle one?**

   A planned build divides work into `plan`, `build`, `edit`, `docs`, `test-write` and `verify`. The last three writing seats carry out pieces that are already planned. Starting them on the cheapest model stretches the subscription further; starting them on the middle one avoids an occasional first-pass gate failure on a subtle test or paragraph.

   - **A — Start `edit`, `docs` and `test-write` on `haiku`, routing to the `design` seat for a plan or split when a worker objects that the piece exceeds its model (`3ec96100` removed automatic per-seat `escalate` ladders).** The judgment seats and `build` run `sonnet`.
   - **B — Keep `haiku` on the read-only seats only, and run every writing and judgment seat on `sonnet`.** More subscription spend per planned item, fewer first-pass failures.

   <!-- vantage: question id=OQ-DSP1 leaning="A — Start edit, docs, and test-write on Haiku 5.5 (seat obstacles route to design)" -->

   _Leaning:_ **A**, because those three seats carry out pieces that are already planned, and `design`-seat routing covers a piece that proves harder than expected.

   **Answer:**

   > _(empty — fill in when decided)_

2. 💬 **OQ-DSP2: When the Claude profile reaches its quota reserve, should the drain pause or spill over to another provider?**

   A policy file lists a second provider on a seat because switching files costs a restart. Once a switch is one command, reaching the subscription's reserve forces a choice. Spilling over keeps items landing unattended; pausing keeps spend inside the subscription you selected and keeps the profile usable on a machine that has only that credential.

   - **A — Pause.** Every seat names only `claude -p` models; when the quota window closes, runs pause until it reopens or you switch profiles.
   - **B — Spill over to the Copilot backends.** Every seat lists its `copilot-gemini` counterpart as a fallback.

   <!-- vantage: question id=OQ-DSP2 leaning="A — Pause cleanly on subscription reserve (pure Claude profile)" -->

   _Leaning:_ **A**, because one-command switching removes the restart cost that mixed-provider fallbacks answer, and a pure profile never spends a second provider's quota unasked.

   **Answer:**

   > _(empty — fill in when decided)_

## Decision Ledger

`D-DSP8`, `D-DSP10` and `D-DSP11` are the owner's rulings and quote the owner's dated words verbatim. Every other row (including `D-DSP18`, `D-DSP19` and `D-DSP20`, recorded from operator requests) is the designer's decision, not an owner ruling; the owner has not ruled on it and may overturn it.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-DSP1"></a>`D-DSP1` | **Designer's decision (the owner may overturn this).** `read_only_seats` and `seat_purposes` are declared once, in the operated repository's `config/tillr/seats.json`. A policy read for a repository with a catalog takes both from it and must map every declared seat; it may map seats the repository does not declare. With no catalog, the policy carries both blocks inline, as today. | 2026-11-19, designer; revised 2026-11-25 | [§3.1](#31-one-canonical-seat-catalog-configtillrseatsjson) | — (`sp4`) |
| <a id="D-DSP2"></a>`D-DSP2` | **Designer's decision (amended 2026-11-26 by `D-DSP18` from an operator request; the owner may overturn this).** A named profile is one file `backend-policy.<name>.json` in the per-user tillr configuration directory, with an optional `summary` (`about` serves as fallback when `summary` is omitted). It is validated in full when tillr reads it (by `list`, `show`, `use`, at startup and at each pass), not by a repository's gate, which cannot reach it. `--policy <path>` keeps working for any file. | 2026-11-19, designer; revised 2026-11-25, 2026-11-26 | [§3.2](#32-per-user-profile-directory-configtillrbackend-policynamejson) | Yes (`e1590b4ecd38`, `40a6ef03fa9c`, `44e4f274`, `c926753e`, `b37fa208`) |
| <a id="D-DSP3"></a>`D-DSP3` | **Designer's decision (the owner may overturn this).** A profile may carry a `hold` block. `tillr drain profile use` and `tillr-drain loop --profile` / `--profiles` refuse a held profile with exit 2, while the checks still validate it in full. | 2026-11-19, designer | [§3.2](#32-per-user-profile-directory-configtillrbackend-policynamejson), [§4.2](#42-operator-command-surface-tillr-drain-profile) | Yes (`44e4f274`, `c926753e`, `b37fa208`) |
| <a id="D-DSP4"></a>`D-DSP4` | **Designer's decision (the owner may overturn this).** The selection is the `seat_profile` row of `drain_runtime_config`, holding the profile's name (or ordered `profiles` list) and no path, or `{"profile": "", "path": "<resolved path>"}` for `--file`. `tillr drain profile` with `list`, `show` and `use` takes the place of the path-only `tillr drain policy set <path>`. | 2026-11-19, designer; revised 2026-11-25, 2026-11-29 | [§4.1](#41-slotting-into-drain_runtime_config-rather-than-beside-it), [§4.2](#42-operator-command-surface-tillr-drain-profile) | Yes (`c926753e`, `b37fa208`) |
| <a id="D-DSP5"></a>`D-DSP5` | **Designer's decision (the owner may overturn this).** A switch needs no restart of the loop or its keeper: `drain.config-changed` wakes the loop, `refreshPolicy` replaces the profile at the next pass boundary (and resets changed share epochs once share epochs land), and an invalid later edit leaves the accepted policy running. | 2026-11-19, designer | [§5.1](#51-zero-restart-reload-at-the-next-pass-boundary) | Yes (`policy_reload.go`, `b37fa208`; share-epoch reset waits on share epochs) |
| <a id="D-DSP6"></a>`D-DSP6` | **Designer's decision (amended 2026-11-30 by [`D-DSP20`](#D-DSP20) from an operator request; the owner may overturn this).** A switch leaves running processes alone, resolves unclaimed workflow nodes against the new profile, starts fresh worker and designer sessions (`seat-changed`) and never resumes one across harnesses or models, scopes `drain.seat-escalated` by profile, moves a quota-paused run onto the new profile's open backend when its own is absent or shut and disallowed, keeps an interrupted run that resumes its recorded session on the recorded backend, and routes an interrupted run restarted from preserved work in a new session to the seat's current backend whenever the seat no longer maps to the recorded one (`D-DSP20`). | 2026-11-19, designer; amended 2026-11-30 | [§5.2](#52-exact-behavior-of-work-and-sessions-in-flight) | Partial: session/escalation/quota rules (`67086b705273`, `ee4d4c67f8fb`, `8ee8f09ce437`) and live `seat_profile` reload (`b37fa208`) built; fresh-session interrupted routing in `sp7` (`D-DSP20`) |
| <a id="D-DSP7"></a>`D-DSP7` | **Designer's decision (the owner may overturn this).** The policy snapshot records `profile` and `source`, and `tillr view status`, `tillr drain profile`, `tillr drain config`, `tillr drain policy`, the observatory header and the `backend-policy` refusal card show the active profile. | 2026-11-19, designer; revised 2026-11-29 | [§6](#6-how-the-operator-and-owner-see-which-profile-is-active) | Partial: `PolicyState`, `tillr drain policy`, `tillr view status`, `ObservatoryHeaderBar` (`b66f99ad3989`, `d8d8fa65f79e`) and `tillr drain profile` (`c926753e`) built; `tillr drain config`, `summary`/`refusal`, and refusal-card naming in `sp5` |
| <a id="D-DSP8"></a>`D-DSP8` | **Owner ruling.** Owner, 2026-11-19: define a Claude subscription profile putting *"as much work as possible to haiku and sonnet on the subscription plan"* with *"fable 5.2 on claude -p for the design seat"*, *"hold that as a profile to switch to in the future"*, *"don't shift workloads yet"*, and allow *"switch[ing] between these seat profiles easily and nam[ing] them."* The slug names `copilot-gemini` and `claude-sub` are the designer's (which the owner may overturn); where the two files live follows `D-DSP10`. | 2026-11-19, owner | [§7](#7-the-first-two-named-profiles) | External to repository (`D-DSP10`) |
| <a id="D-DSP9"></a>`D-DSP9` | **Designer's decision (the owner may overturn this).** Revises [OQ-TC2](./tillr-convergence.md#OQ-TC2): a named profile of harness and model tiers is a lasting control, not a stopgap on the way to a model-free seat map, and it is a per-user file, which that decision had rejected. The seat catalog removes the repeated blocks, and the untracked store keeps each machine's selection local. | 2026-11-19, designer; revised 2026-11-25 | [§8](#8-relation-to-the-per-machine-backend-policy-stopgap) | — (`sp4`, `sp6`) |
| <a id="D-DSP10"></a>`D-DSP10` | **Owner ruling.** Owner, 2026-11-24: these seat profiles are "personal preference" and belong with a person's own configuration, not in this repository. The designer reads it as: profiles are a person's own files and no repository tracks one. | 2026-11-24, owner | [§2](#2-boundary-and-vocabulary-what-a-seat-profile-is-and-is-not), [§3.2](#32-per-user-profile-directory-configtillrbackend-policynamejson) | Yes: owner's policies left this repository on 2026-11-24, and `ResolveConfigDir` / `ResolveProfilePath` shipped in `e1590b4ecd38` |
| <a id="D-DSP11"></a>`D-DSP11` | **Owner ruling.** Owner, 2026-11-24: "we also need to have a way to ship profiles from a personal pack into jails or with manual staging somewhere for other setups". | 2026-11-24, owner | [§3.3](#33-how-a-profile-reaches-a-machine-a-personal-pack-or-by-hand) | Yes (`e1590b4ecd38`, `d8d8fa65f79e`, `44e4f274`) |
| <a id="D-DSP12"></a>`D-DSP12` | **Designer's decision (amended 2026-11-26 by `D-DSP18` from an operator request; the owner may overturn this).** The per-user directory is `$TILLR_CONFIG_DIR` (absolute, else refused), else `$XDG_CONFIG_HOME/tillr` (when `XDG_CONFIG_HOME` is absolute), else `$HOME/.config/tillr` on every platform. It holds `backend-policy.<name>.json` and an optional `drain.json` naming the person's default. Tillr only reads it. | 2026-11-25, designer; revised 2026-11-26 | [§3.2](#32-per-user-profile-directory-configtillrbackend-policynamejson) | Yes (`e1590b4ecd38`, `44e4f274`) |
| <a id="D-DSP13"></a>`D-DSP13` | **Designer's decision (the owner may overturn this).** A personal pack delivers profiles with one `files` contribution into `.config/tillr`; a setup without yolo places the files by hand. From tillr the pack path needs a home-relative default, read-only use, built-in adapter names, a selection stored by name and a reload by content; the hand path needs nothing more. The tillr pack carries no profile. | 2026-11-25, designer; revised 2026-11-28 | [§3.3](#33-how-a-profile-reaches-a-machine-a-personal-pack-or-by-hand) | Yes (`e1590b4ecd38`, `44e4f274`, `b37fa208`) |
| <a id="D-DSP14"></a>`D-DSP14` | **Designer's decision (the owner may overturn this).** `config/tillr/backend-policy.json` is the specimen and carries `"example": true`. Tests load it, a fresh clone copies it, a read-only face accepts it when named, and the loop and the recovery command refuse to dispatch on it. A repository may track a real policy at that path. | 2026-11-25, designer | [§3.4](#34-the-repositorys-example-file-and-what-a-fresh-clone-can-do-with-it) | Yes (`44e4f274`) |
| <a id="D-DSP15"></a>`D-DSP15` | **Designer's decision (amended 2026-11-26 by `D-DSP18` and 2026-11-28 by `D-DSP19` from operator requests, and extended to ordered lists by [`D-QPS1`](../reference/tillr-quota-profile-switching.md#D-QPS1)); the owner may overturn this.** Lookup order on a fresh start: CLI option (`--policy <file>`, winning over `--profiles` / `--profile`, else `--profiles` / `--profile`), then stored runtime selection (`seat_profile` in `drain_runtime_config`, `b37fa208`; outranks inherited boot `argv` on an in-place `exec` restart when `TILLR_RESTART_REQUEST` is set), then `.tillr.toml` (`[drain] policy`, winning over `profiles` / `profile`, else `profiles` / `profile`), then environment variable (`TILLR_DRAIN_POLICY`, winning over `TILLR_DRAIN_PROFILES` / `TILLR_DRAIN_PROFILE`, else `TILLR_DRAIN_PROFILES` / `TILLR_DRAIN_PROFILE`), then the person's `drain.json` (`44e4f274`), then the only ready per-user profile (`44e4f274`), then `<root>/config/tillr/backend-policy.json`. Any higher rung overrides every spelling at lower rungs; an active rung that names something unusable refuses with exit 2 and never falls through. No default profile name is compiled into the code. | 2026-11-25, designer; revised 2026-11-26, 2026-11-28 | [§4.1](#41-slotting-into-drain_runtime_config-rather-than-beside-it) | Yes (`e1590b4ecd38`, `d8d8fa65f79e`, `40a6ef03fa9c`, `44e4f274`, `b37fa208`) |
| <a id="D-DSP16"></a>`D-DSP16` | **Designer's decision (the owner may overturn this).** At startup (`44e4f274`) the loop prints the file it took, the profile's name, the rung that chose it and the rungs skipped. With no usable policy it exits 2 and lists every rung with what it found. | 2026-11-25, designer | [§4.3](#43-what-the-loop-says-at-startup-and-when-it-refuses) | Yes (`b66f99ad3989`, `44e4f274`) |
| <a id="D-DSP17"></a>`D-DSP17` | **Designer's decision (the owner may overturn this).** The former third question, on which of the owner's other policies this repository would carry as tracked profiles, is withdrawn by the designer: after `D-DSP10` the repository carries none, and which policies a person keeps as profiles is that person's own. | 2026-11-25, designer | [§7](#7-the-first-two-named-profiles) | n/a |
| <a id="D-DSP18"></a>`D-DSP18` | **From an operator request; the designer's decision, not an owner ruling (the owner may overturn it).** Amends `D-DSP2`, `D-DSP12` and `D-DSP15` (and is itself amended by `D-DSP19` to add `[drain] policy`, `TILLR_DRAIN_*`, and fresh-start CLI precedence): named profile files live directly in the per-user tillr configuration directory (`$TILLR_CONFIG_DIR` when set and non-empty — absolute, else refused; else `$XDG_CONFIG_HOME/tillr` when absolute; else `$HOME/.config/tillr`) as `backend-policy.<name>.json` (`<name>` matching `[a-z0-9][a-z0-9_-]*`, with `summary` optional so existing policy files load unchanged). `tillr-drain loop` (and `tillr drain loop`) gains `--profile <name>`, and `.tillr.toml` gains optional `[drain] profile = "<name>"` (`Settings.Drain.Profile` in `tools/tillr/settings`, validated against `[a-z0-9][a-z0-9_-]*` and appended as `drain.profile="<name>"` in `StartupLine()` when set). When `--profile <name>` or `[drain] profile` names a valid `<name>` whose `backend-policy.<name>.json` does not exist in `<config-dir>`, startup (and `--check`) exits 2 naming `<name>`, `<config-dir>`, and the sorted profile names that exist there (or that none exist). **Rejected:** `profiles/<name>.json` subdirectory; requiring `summary` to load a profile; exiting 2 when both `--policy` and `--profile` are passed; forbidding `[drain] profile` in `.tillr.toml`. | 2026-11-26, designer, from an operator request; amended 2026-11-28 | [§3.2](#32-per-user-profile-directory-configtillrbackend-policynamejson), [§4.1](#41-slotting-into-drain_runtime_config-rather-than-beside-it), [§4.3](#43-what-the-loop-says-at-startup-and-when-it-refuses) | Yes (`e1590b4ecd38`) |
| <a id="D-DSP19"></a>`D-DSP19` | **From an operator request; the designer's decision, not an owner ruling (the owner may overturn it).** Amends `D-DSP15` and `D-DSP18` and pairs with [`D-LD11`](./tillr-live-drain-config.md#7-decision-ledger): every standing `tillr-drain loop` start option (`25` options; excluding only `--check`, `--migrate-owner-questions`, `--now`, and `--root`) maps uniformly to environment variable `TILLR_DRAIN_<UPPER_SNAKE>` (checked via `os.LookupEnv`) and `.tillr.toml` key `[drain] <snake_case>` (keeping existing `[drain] profile`, `[lanes] express` in `[lanes]`, and `[brief] template` / `[worktrees]` `max_count` & `disk_budget_bytes` as `.tillr.toml`-rung aliases that refuse conflicting values; conflicting `max-agents` and `lanes` values at the same rung also refuse with exit 2). `.tillr.toml` carries both `[drain] profile = "<name>"` (per-user profile name) and `[drain] policy = "<path>"` (clean `<root>`-relative file path via `validRepoFilePath`, resolved against `<root>` via `filepath.Join(root, filepath.FromSlash(path))` rather than `os.Getwd()` or machine-only absolute paths; `lane_root` uses `cleanChecksDir`, and `brief_template`, `store`, `questions_index` use `validRepoFilePath`). Precedence on a fresh start: CLI option > saved runtime target in `drain_runtime_config` (where the option has one; outranks inherited boot `argv` on `TILLR_RESTART_REQUEST` in-place `exec` restarts per `D-LD10`) > `.tillr.toml` > `TILLR_DRAIN_<OPTION>` > built-in default. An active `TILLR_DRAIN_<OPTION>` with an invalid or missing value refuses with exit 2 naming the variable and value (never skipped). `tillr-drain loop` start lines and `tillr drain policy` (via `PolicyState`) report each effective start value and its source; `tillr-drain keep` and `just tillr-restart` pass `TILLR_DRAIN_*` through unchanged without synthesizing unset CLI flags, and `tools/tillr-drain/README.md` documents the variables, excluded flags, and precedence order. **Rejected:** per-option custom env/TOML names; `environment > .tillr.toml`; skipping invalid `TILLR_DRAIN_*` values; allowing machine-only absolute paths in tracked `.tillr.toml` `[drain]` path keys; ranking `seat_profile` above an explicit fresh-start CLI flag. | 2026-11-28, designer, from an operator request | [§4.1](#41-slotting-into-drain_runtime_config-rather-than-beside-it), [§4.4](#44-uniform-environment-and-tillrtoml-start-defaults-for-tillr-drain-loop), [§6](#6-how-the-operator-and-owner-see-which-profile-is-active) | Yes (`d8d8fa65f79e`) |
| <a id="D-DSP20"></a>`D-DSP20` | **From an operator request; the designer's decision, not an owner ruling (the owner may overturn it).** Amends [`D-DSP6`](#D-DSP6) without closing or guessing [`OQ-FB8`](./tillr-fallback-inventory.md#OQ-FB8): (1) an interrupted run that **resumes its recorded session** restarts on its **recorded backend** (`d.RunRequest.Backend` / `rec.Backend`, provided that row remains in `Backends`), identified from recorded facts by an unexamined `drain.started` claim (no `drain.examined`) with either `runs.state = 'paused'` (`EndRestart`, including `ReclaimOrphanedResume`, row `S15` of [`tillr-fallback-inventory.md` §3](./tillr-fallback-inventory.md#3-the-inventory), without an active `drain.quota-paused` on a shut unmapped backend) or `drain.orphaned` carrying `resume_after_restart: true` (row `S16`, while [`OQ-FB8`](./tillr-fallback-inventory.md#OQ-FB8) remains open; `run_lost != ""` holds as `run-lost`), which `pendingDecision` settles via `ActionSettle` -> `runContinuation` (`Resume: true`, `FreshSession: false`); (2) an interrupted run **restarted from preserved work in a new session** (`Resume: false`, `SessionTurn: false`) — identified from recorded facts either in [`plan.go`](../../tools/tillr-drain/drain/plan.go) by `drain.examined` plus `AttemptInterrupted` from `ReadInterruptedRuns` (`end_cause = 'signal'` or `drain.orphaned` with no subsequent `run.resume`), or in [`pass.go`](../../tools/tillr-drain/drain/pass.go) by a ready `WorkflowRestart` with `InfrastructureFrom == ""` and `RepeatedCall == nil` from `restartInterruptedNode` / `parallelInterrupted` (`end_cause = 'signal'`) or `drain.orphaned` with `resume_after_restart: false` and `run_lost == ""` — is a **new attempt for routing** (`ResolveInterruptedBackend` in [`backend_move.go`](../../tools/tillr-drain/internal/policy/backend_move.go)): it keeps `prevBackend` (`move == nil`, `SelectSeat = false`) while `SeatAllowsBackend(policy, itemID, seat, prevBackend)` holds (preserving proportional-share draws per row `X10` of [`tillr-fallback-inventory.md` §3](./tillr-fallback-inventory.md#3-the-inventory)), and moves to `SeatCurrentBackend(policy, itemID, seat)` (with `SeatMayStart`, `SelectSeat` on share lists, and a recorded `drain.backend-moved` event carrying `Reason: "profile-changed"`, `ReasonBackendWindow`, or `ReasonBackendMissing`) whenever `!SeatAllowsBackend`, **even when `prevBackend` stays open and unmapped in `Backends` so candidate repairs in [`conflict.go`](../../tools/tillr-drain/drain/conflict.go) can finish**. Verified by `TestInterruptedRunWithoutResumableSessionMovesToSeatCurrentBackendWhenOldBackendKeptUnmapped` in [`backend_move_test.go`](../../tools/tillr-drain/drain/backend_move_test.go), with [`tools/tillr-drain/README.md`](../../tools/tillr-drain/README.md) updated to state both cases. **Rejected:** requiring operators to delete unmapped backend rows needed by candidate repairs; changing `ResolveStepBackend` globally so candidate repairs or [`D-JL24`](../reference/tillr-judge-and-lifecycle.md#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27) infrastructure retries lose their recorded backend; closing or guessing [`OQ-FB8`](./tillr-fallback-inventory.md#OQ-FB8). | 2026-11-30, designer, from an operator request | [§5.2](#52-exact-behavior-of-work-and-sessions-in-flight) | — (`sp7`; [`tools/tillr-drain/README.md`](../../tools/tillr-drain/README.md) updated) |

## Build Slices

Each slice is one landing with its tests. Slice 1 (`D-DSP18`) shipped in `e1590b4ecd38`, Slice 2 (`D-DSP19`) shipped in `d8d8fa65f79e`, [quota profile switching](../reference/tillr-quota-profile-switching.md) (`40a6ef03fa9c`, `b66f99ad3989`, `67086b705273`, `ee4d4c67f8fb`, `8ee8f09ce437`) delivered ordered profile lists, [`D-DSP6`](#D-DSP6) in-flight session safety, and initial active-profile read surfaces, and Tasks `sp1`–`sp3` shipped in `44e4f274`, `c926753e`, and `b37fa208`. The remaining work is staged as sequential single-commit build tasks `sp4` through `sp7` in [`tillr-seat-profiles-plan.md`](./tillr-seat-profiles-plan.md), none of which waits on [`OQ-DSP1`](#OQ-DSP1), [`OQ-DSP2`](#OQ-DSP2), or [`OQ-FB8`](./tillr-fallback-inventory.md#OQ-FB8).

1. **Choosing a profile by name (`--profile <name>` and `[drain] profile`, `D-DSP18`, built in `e1590b4ecd38`).** Resolve the per-user tillr configuration directory (`D-DSP12`), add `[drain] profile = "<name>"` to `tools/tillr/settings` and `--profile <name>` to `tillr-drain loop`, keep `--policy <file>` winning when both are given, select `<config-dir>/backend-policy.<name>.json` when `--profile` or `[drain] profile` is set, keep `<root>/config/tillr/backend-policy.json` when none is set, and refuse a missing `<name>` with exit 2 listing the sorted `backend-policy.<name>.json` names that exist in `<config-dir>`.
2. **Uniform start-option defaults across `TILLR_DRAIN_<OPTION>` and `[drain] <option>` (`D-DSP19`, [`D-LD11`](./tillr-live-drain-config.md#7-decision-ledger), built in `d8d8fa65f79e`).** Add the `25` `[drain] <snake_case>` settings (including `[drain] policy`, `[drain] lanes`, `[drain] max_agents`, `<root>`-relative path validation, and alias conflict checks) in `tools/tillr/settings`, resolve `CLI option > saved scale target > .tillr.toml > TILLR_DRAIN_<OPTION> > built-in default` in `tools/tillr-drain`, refuse invalid active `TILLR_DRAIN_*` values with exit 2 naming variable and value, show each value and its source on the loop start line and in `tillr drain policy` (`PolicyState`), keep `tillr-drain keep` and `just tillr-restart` passing `TILLR_DRAIN_*` through without synthesizing unset flags, and document the variables, excluded options (`--check`, `--migrate-owner-questions`, `--now`, `--root`), and precedence in `tools/tillr-drain/README.md`.
3. **Unasked fallback rungs, `summary`/`hold` schema, startup report, and `"example": true` (`D-DSP2`, `D-DSP3`, `D-DSP14`–`D-DSP16`, Task `sp1`, built in `44e4f274`).** Add `summary`, `hold` (with exit-2 refusal on selection) and `"example": true` to `Policy` (plus built-in adapter names and `"example": true` on `config/tillr/backend-policy.json`), share the resolver with `examine`, add `drain.json` (`user-default`) and `sole-profile` rungs between `TILLR_DRAIN_*` and `<root>/config/tillr/backend-policy.json`, refuse to dispatch on `"example": true` while keeping `tillr drain why --policy` accepting it, and print the skipped-rungs report and multi-rung refusal list (`D-DSP16`).
4. **The documents that state the old default (Task `sp6`, after `sp4`–`sp5`).** `README.md` (the `--policy ~/.config/tillr/my-policy.json` walkthrough becomes `backend-policy.<name>.json` with `--profile`), [the live drain configuration](./tillr-live-drain-config.md), `tools/tillr-drain/README.md`, `tools/tillr-view/README.md`, `yolo-packs/tillr/skills/tillr-operating/SKILL.md`, and [OQ-TC2](./tillr-convergence.md#OQ-TC2) (`D-DSP9`), plus re-stamping [`tillr-seat-profiles-plan.md`](./tillr-seat-profiles-plan.md).
5. **`tillr drain profile list` and `show` (`D-DSP2`, `D-DSP3`, `D-DSP4`, Task `sp2`, built in `c926753e`).** Read-only: the directory and how it was arrived at, every profile's state (`active`, `ready`, `held`, `invalid`), ignored malformed filenames, and `summary` (falling back to `about` when omitted), plus `show [<name>]` in text and `--json`.
6. **The stored selection (`D-DSP4` to `D-DSP6`, Task `sp3`, built in `b37fa208`).** The `seat_profile` row in `drain_runtime_config`, `tillr drain profile use <name> [<name>...]` and `use --file <path>`, rung 2 of the lookup (with fresh-start CLI replacement and in-place `exec` restart persistence), and zero-restart reload at a pass boundary on top of the already-built `D-DSP6` in-flight session rules (`67086b705273`, `ee4d4c67f8fb`, `8ee8f09ce437`).
7. **The seat catalog (`D-DSP1`, Task `sp4`).** `config/tillr/seats.json`, the loader (and `tillr/watch` / `tillr doctor`) taking both blocks from it, and the full-seat check against it.
8. **The remaining read surfaces (`D-DSP7`, Task `sp5`).** `tillr drain config` (`--json` and `--reset`), `tillr view status` (`custom (<path>)` and `[reload refused]`), `summary` and `refusal` in the observatory header (`ProfilePill`), and profile naming on the `backend-policy` refusal row.
9. **Fresh-session interrupted-run backend routing (`D-DSP20`, Task `sp7`).** Add `ResolveInterruptedBackend` in [`backend_move.go`](../../tools/tillr-drain/internal/policy/backend_move.go) and wire [`plan.go`](../../tools/tillr-drain/drain/plan.go) and [`pass.go`](../../tools/tillr-drain/drain/pass.go) (plus [`seat_shares.go`](../../tools/tillr-drain/drain/seat_shares.go) when `move != nil`) so an interrupted run with no resumable session keeps `prevBackend` while `SeatAllowsBackend` holds and moves to the seat's current backend with `drain.backend-moved` whenever `!SeatAllowsBackend`, even when `prevBackend` stays open and unmapped in `Backends`, covered by `TestInterruptedRunWithoutResumableSessionMovesToSeatCurrentBackendWhenOldBackendKeptUnmapped` in [`backend_move_test.go`](../../tools/tillr-drain/drain/backend_move_test.go).

Not a slice of this repository: the owner's personal pack with `copilot-gemini` and the held `claude-sub` (`D-DSP8`), which the owner keeps where `D-DSP10` puts it. It can be written now.
