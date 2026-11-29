---
title: "Self-Hosted Tillr Building, Watchable in the Observatory"
status: in-review
stage: DESIGN
updated: 2026-11-29
tags:
  - tillr
  - self-hosting
  - observatory
  - distribution
  - design
summary: "How tillr runs the source its own trunk holds, with no relaunch between a landing and its use. Restart on request, per-step question holds, pre-gate pack regeneration and the observatory server's planner sibling resolution are built; full sibling resolution across tillr, tillr-drain and tillr-loop and conditional front-end builds in tillr-roll are planned in tillr-selfhosted-build-plan.md with no question hold, while the Section 4 source launcher and Git-based pack delivery wait on OQ-SH4."
next: "Slices 1 and 2 in tillr-selfhosted-build-plan.md (D-SH1 sibling resolution and OQ-SH3 front-end rebuild in tillr-roll) wait on no question; the owner rules OQ-SH4 before Slices 3 and 4 (the Section 4 source launcher and Git-based pack delivery) run."
---

# Self-Hosted Tillr Building, Watchable in the Observatory

**Status:** 2026-11-29. Partly built; [§2](#2-what-is-built-and-what-is-left) says which parts, each checked against the tree on that date, and [the companion build plan](./tillr-selfhosted-build-plan.md) sequences what remains. Other workspaces' tillr follows every landing ([OQ-SH2](#OQ-SH2)) and is to be delivered from what Git holds (`D-SH6`); how tillr builds from Git and whether this workspace keeps [§4](#4-what-is-left-to-build-the-source-launcher)'s command-time source launcher are open in [OQ-SH4](#OQ-SH4). Under [per-step question holds](./tillr-per-step-question-holds.md), `D-SH1` sibling resolution and [OQ-SH3](#OQ-SH3) front-end rebuilding in `tillr-roll` wait on no question, while [§4](#4-what-is-left-to-build-the-source-launcher) and [§5](#5-the-packs-copy-of-the-source-what-it-is-for-and-what-it-costs) wait on [OQ-SH4](#OQ-SH4).

> **In short.** The loop should run the code its own trunk holds, with nothing to relaunch between a landing and its use. What is left of that is one rule for the launchers: every tillr program is built from the main checkout's source and finds its sibling programs beside itself, never through `PATH`.

**Why it matters.** A source build that the launcher cannot see produces wrong conclusions: a stale binary's behavior is read as the current source's. And a source build that opens the live store migrates it forward and locks out every launched binary, a one-way door.

**The shape.** One source launcher per program, a rule that sibling programs are resolved from the executable's own directory and a partial set is refused, and a store check on every read.

**Cost.** One final relaunch to install the launchers, and a cold build of one to three seconds whenever the tillr source changes. It forecloses editing the main checkout's `tools/` uncommitted while the loop runs.

**Start at [§3](#3-mechanism-and-one-writer-rules)**, the mechanism. [§5](#5-the-packs-copy-of-the-source-what-it-is-for-and-what-it-costs) frames [OQ-SH4](#OQ-SH4).

**Needs your ruling:** [OQ-SH4](#OQ-SH4).

**Reads with:** [tillr-selfhosted-build-plan.md](./tillr-selfhosted-build-plan.md) (the companion build plan and per-task question waits), [tillr-restart.md](../reference/tillr-restart.md) (owns restarting and the roll command that turns the trunk into running binaries), [tillr-distribution.md](../reference/tillr-distribution.md) (the launcher this implements, [Build and delivery](../reference/tillr-distribution.md#build-and-delivery)), [installing-tillr-outside-yolo.md](./installing-tillr-outside-yolo.md) (shares the sibling-binary resolution seam of `D-SH1`), [tillr-convergence.md](./tillr-convergence.md) (its decision `D-TC5` on copies a pipeline derives), and [observatory-redesign.md](../reference/observatory-redesign.md) (the observatory reference, which this design does not sequence).

**Words.** A **pack** is a directory under `yolo-packs/` that yolo renders into an agent's home; the tillr pack is what puts `tillr` on `PATH` in a workspace ([its README](../../yolo-packs/tillr/README.md)). The **pack's copy** is the copy of tillr's source the pack ships, which the code and the recipes call the mirror. A **launcher** is the small program on `PATH` that builds a tillr binary on first use and then runs it. The **main checkout** is the repository's main worktree, as opposed to a lane's linked worktree. [The vocabulary](./tillr-vocabulary.md#5-the-words) defines fence, gate and lane.

## 1. Goal and Testable End State

Self-hosted building holds when two behaviors can be checked:

1. **Tree code is live without a relaunch.** After a change to `tools/tillr*` lands on `main`, the next command-line call runs the new code with no workspace relaunch and no `PATH` edit. A call that reuses a build starts no Go process.
2. **A candidate build cannot poison the trunk or the live store.** A worker in its own worktree never opens the main checkout's `.tillr/state.db` and never replaces the binaries the loop runs. A broken build fails inside its lane or at the gate, before `main` moves.

## 2. What Is Built and What Is Left

| Part | State |
| :--- | :--- |
| **Sibling resolution across tillr binaries** (`D-SH1`, [§3](#3-mechanism-and-one-writer-rules); Task `s1` in [the build plan](./tillr-selfhosted-build-plan.md)) | Partly built; waits on no question. The observatory server resolves `tillr-drain` beside `os.Executable()` or by same-digest pack sibling before `PATH` ([`tools/tillr-view/siblings.go`](../../tools/tillr-view/siblings.go), covered by `TestPlannerResolutionPrefersTheSiblingOverPATH`). `resolve` in [`tools/tillr-cli/main.go`](../../tools/tillr-cli/main.go), `requireBinary` and `revisionCheck` in [`tools/tillr-loop/loop/loop.go`](../../tools/tillr-loop/loop/loop.go), and the default `run-bin`, `item-bin` and `heavy-gate` options in [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go) still resolve bare names through `exec.LookPath` and do not refuse a partial bundle directory. |
| **The main-tree source launcher** ([§4](#4-what-is-left-to-build-the-source-launcher), `D-SH2` and launcher half of `D-SH3`; Task `s3` in [the build plan](./tillr-selfhosted-build-plan.md)) | Not built, and awaiting [OQ-SH4](#OQ-SH4) (whose Option C retires [§4](#4-what-is-left-to-build-the-source-launcher)). `rg -n 'TILLR_SOURCE_ROOT' tools/ yolo-packs/` returns nothing, the eleven launchers in `yolo-packs/tillr/programs/` build from the installed pack copy under `~/.local/share/tillr`, and the `tillr-build` recipe in [`.justfile`](../../.justfile) builds from `refs/tillr/green` into a directory that has to be put on `PATH` by hand. |
| **Restart on request** ([OQ-SH1](#OQ-SH1)) | Built, by [the restart reference](../reference/tillr-restart.md): neither the loop nor the observatory server watches for new code; each restarts when asked, and this repository asks after a landing that touched tillr. |
| **The front end in a rolled build** ([OQ-SH3](#OQ-SH3); Task `s2` in [the build plan](./tillr-selfhosted-build-plan.md)) | Partly built; waits on no question. `tillr-roll` is now a Go module ([`tools/tillr-roll/roll/roll.go`](../../tools/tillr-roll/roll/roll.go)): `CleanCheckout` copies an already-built `tools/tillr-view/web/dist` from the main checkout into its detached build tree and `InstallCommit` builds `tillr-view` with `-tags observatory` when `web/dist/index.html` exists, while `packmirror.Sync` ([`tools/tillr/packmirror/packmirror.go`](../../tools/tillr/packmirror/packmirror.go)) builds `yolo-packs/tillr/files/local/share/tillr/tillr-view/web/dist` keyed by `ComputeWebSourceDigest`. `tillr-roll` itself does not run the Node/Vite build when front-end inputs changed: `rg -n -i 'npm\|vite' tools/tillr-roll/` returns nothing. |
| **Holding work on an open question** | Built and narrowed to per-task waits ([per-step question holds](./tillr-per-step-question-holds.md), `planner.questionState` and `openDesignState` in [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go)): the planner reads questions from Vantage's index and holds tasks whose recorded question waits are open (`question-open`), while independent companion-plan tasks build immediately. |
| **The fence and pre-gate sync cover the pack's copy** | Built: a lane fenced to a tillr module may write that module's copy (`TestFencePathsDeriveTheGateCompanions`), and `prepareCandidate` in [`tools/tillr-drain/drain/retire.go`](../../tools/tillr-drain/drain/retire.go) calls `StagePackMirror` ([`tools/tillr-drain/internal/boundary/pack_mirror.go`](../../tools/tillr-drain/internal/boundary/pack_mirror.go)) to regenerate touched mirrored modules before gating (`D-TC5`), though the brief templates still ask workers to run `just pack-sync` and every `tools/tillr*` change is still committed twice. |
| **Delivering the pack from Git instead of a committed copy** ([§5](#5-the-packs-copy-of-the-source-what-it-is-for-and-what-it-costs), `D-SH6`; Task `s4` in [the build plan](./tillr-selfhosted-build-plan.md)) | Not built, and awaiting [OQ-SH4](#OQ-SH4). Other workspaces follow every landing today because `yolo-packs/tillr/files/local/share/tillr/` is committed on every `tools/tillr*` landing. |
| **The read faces refuse a missing or unreadable store** (`D-SH4`) | Built in `tools/tillr-view`: `storeVerdictFor` names a missing store, an unreadable one and one whose schema is newer than the binary. |

## 3. Mechanism and One-Writer Rules

Three designer rules (`D-SH1` through `D-SH4`; the owner has not ruled on them directly and may overturn them):

- **The launcher slot is a pointer, and it is classified before anything is written.** A slot is one of: absent; a deployed binary; a link into this checkout, which builds or reuses the tree as it stands; a link into a *different* checkout; or something foreign. A link into a different checkout is refused, and that is the case tillr most needs: a worker's worktree must never silently run its own ungated code. Every command says what it replaced.
- **A build is a matched bundle keyed by its inputs.** The inputs are `tools/tillr/*`, every `tools/tillr-*/` module and the front end's source, hashed by path, kind and content. A later call with the same hash reuses the bundle; publication is a write to a temporary name and then a move. The bundle also records which tree it came from, because an uncommitted tree can hash the same as a clean one.
- **The source is the main checkout's, and siblings resolve beside the running binary.** Under `D-SH2` (if kept under [OQ-SH4](#OQ-SH4)), the launcher takes `tools/` from an explicit `TILLR_SOURCE_ROOT`, else the main worktree of the repository it is run in, else the installed copy; a linked worktree therefore resolves back to the main checkout and runs gated code, and every launcher prints the tree, the hash, and whether it built or reused. Under `D-SH1` (shared with [`installing-tillr-outside-yolo.md`](./installing-tillr-outside-yolo.md#52-how-an-installed-copy-finds-its-files-and-sibling-binaries)), `tillr`, `tillr-drain` and `tillr-loop` resolve sibling `tillr-*` binaries from an explicit flag/path first, then a staged `.tillr-schema-roll-<self-digest>` companion directory when present for the running `tillr-drain` digest, then `<realExeDir>/<target>` beside the resolved `os.Executable()` (stripping Linux's `" (deleted)"` suffix after an atomic rename). When `os.Executable()` is a lazy pack-cache binary (`<name>-<64-hex>`), `<realExeDir>/<target>-<64-hex>` is checked first and `PATH` compiles a not-yet-built sibling from the pack; when `os.Executable()` is a plain `tillr` or `tillr-*` binary inside a bundle directory (a directory holding at least one other plain `tillr` or `tillr-*` executable) and `<realExeDir>/<target>` is missing, resolution refuses the partial bundle instead of falling back to `PATH`. Only a lone standalone or `go test` binary with no sibling bundle beside it falls back to `PATH`.

One `main` tree feeds every process in the main checkout, so sharing a store between versions is not needed: a binary older than the store's schema is refused. A candidate whose Go or front-end build fails is refused at the gate, before the landing.

| Surface | The one writer | When it fails |
| :--- | :--- | :--- |
| The main checkout's `.tillr/state.db` | The loop's own `tillr-*` programs, running on `main`. Lanes use stores of their own. | The read faces open it read-only and check it on every read; a missing, unreadable or newer store is refused, never shown from memory. |
| The main checkout and `refs/heads/main` | The lander, one landing at a time. | An uncommitted change in the main checkout stops dispatch. A failed candidate build is refused at the gate and `main` does not move. |
| The build cache | The launcher: a temporary output per process, moved into place, and then the `current` link is switched. | A compiler error deletes the temporary output, leaves the previous build in place, does not fall back to it silently, and exits non-zero with the compiler's output. |

## 4. What Is Left to Build: the Source Launcher

One designer-specified step (`D-SH2` and the launcher half of `D-SH3`, overturnable by the owner), held on [OQ-SH4](#OQ-SH4) because Options A and B keep it while Option C drops it in favor of host-built `PATH` binaries plus `tillr-roll`. When kept, it makes these true: the launcher slot is classified, including the refusal of a link into another checkout; one bundle per source hash, reused and published atomically; siblings resolved beside the executable, a partial set refused; and every launcher prints tree and hash.

**How to check it.** Copy the tree to a scratch checkout, edit one string in `tools/tillr-view`, and run `tillr view status` there. It prints a new hash and that it built. A second call prints that it reused the build and starts no Go process. Then point the slot at another checkout and confirm the launcher refuses.

**What it costs.** One final relaunch of the workspace to install the launchers. After it, a change to tillr needs none.

## 5. The Pack's Copy of the Source: What It Is For and What It Costs

**What is ruled ([OQ-SH2](#OQ-SH2), `D-SH6`).** On 2026-11-20 the owner ruled [OQ-SH2](#OQ-SH2): `"A — follow every landing: a stale tillr in another workspace fails silently, while the doubled history is a cost only machines pay."` Together with that ruling the owner added `D-SH6`: `" it should jsut read from git, like pi fork does"`. Other workspaces' `tillr` therefore follows every landing rather than waiting for a manual publish command, and is to be delivered by reading and building from what Git holds rather than from a committed copy of the source (`just pack-docs` stays a publish step for documentation only).

**What the pack copy is today.** `just pack-sync`, a recipe in [`.justfile`](../../.justfile) backed by `packmirror.Sync` in [`tools/tillr/packmirror/packmirror.go`](../../tools/tillr/packmirror/packmirror.go), mirrors twelve `tools/tillr*` Go modules (`Shipped` in `packmirror.go` and `Modules` in [`tools/tillr/packsync/packsync.go`](../../tools/tillr/packsync/packsync.go), including the Go ports of `tillr-trace` and `tillr-roll`) plus `tools/tillr-loop/`, `config/tillr/workflows/`, `tillr/buildstamp/support-revision`, and the pre-built `tillr-view/web/dist` bundle into `yolo-packs/tillr/files/local/share/tillr/`. [`tools/tillr/cmd/pack-sync-check`](../../tools/tillr/cmd/pack-sync-check) (`tools/tillr/packsync`) fails when a copy differs from its source, and the gate runs that test as its fast `pack-sync` check ([`tools/gate/checks/pack-sync.json`](../../tools/gate/checks/pack-sync.json)). Each of the eleven `program` launchers in [`yolo-packs/tillr/pack.json`](../../yolo-packs/tillr/pack.json) builds from the copy once per source hash; that copy is what puts `tillr` on `PATH` in a workspace that has no `tools/`, and, until [OQ-SH4](#OQ-SH4) is built, in this repository's own workspace too.

**What that copy costs.**

- **Every change is written twice.** Over one nine-day span, `git log --numstat` counted 283,927 lines added under `tools/tillr*` and 304,304 under the copy.
- **Every worker brief still asks for the recipe.** Both [`config/tillr/brief-template.md`](../../config/tillr/brief-template.md) (configured in [`.tillr.toml`](../../.tillr.toml)) and [`tools/tillr-run/backends/brief-template.md`](../../tools/tillr-run/backends/brief-template.md) tell a run that touches `tools/tillr*` to run `just pack-sync` and commit the copy in the same commit.
- **The check rarely fails.** The fence covers the copy, the brief carries that line, and `prepareCandidate` in [`tools/tillr-drain/drain/retire.go`](../../tools/tillr-drain/drain/retire.go) calls `StagePackMirror` ([`tools/tillr-drain/internal/boundary/pack_mirror.go`](../../tools/tillr-drain/internal/boundary/pack_mirror.go)) to regenerate touched mirrored modules before gating. In an earlier sample of 101 gate reports, 61 ran the check and all passed, and 40 skipped it because nothing it reads had changed. It takes about a quarter of a second.

**How delivery from Git differs from regenerating the copy.** [The convergence design](./tillr-convergence.md#decision-ledger)'s `D-TC5` (a designer decision, now built in `StagePackMirror`) keeps the committed directory under `yolo-packs/tillr/files/local/share/tillr/` and regenerates touched modules before the gate, while every `tools/tillr*` change is still written twice on `main` and compiled lazily in each workspace. Delivery from Git commits no copy of the source in `yolo-packs/`: on launch, yolo fetches a named branch on the host, builds it once, holds the last good build when a newer commit fails, and delivers the built result into every workspace. That gives the policy of [OQ-SH2](#OQ-SH2) while removing the committed copy, `just pack-sync`, the module `pack-sync` check and the doubled history, and it retires `StagePackMirror`'s source-mirror regeneration once built.

**Why `D-SH6` leaves a concrete choice ([OQ-SH4](#OQ-SH4)).** Two facts admit more than one design:

- **How yolo builds `tillr` from Git.** A yolo program built from a Git URL (`via: "source"`) has to name a base pack over an external upstream (`fork_of`). Tillr has no external upstream: its source is `tools/tillr*` on `main` in this repository, where [`.tillr.toml`](../../.tillr.toml) `[push] what = "green"` advances `origin/main` only to commits the heavy proof has passed. [`yolo-packs/tillr/pack.json`](../../yolo-packs/tillr/pack.json) delivers eleven Go programs (`tillr` plus ten `tillr-*` utilities; `tillr-roll` is built from the checkout by `.justfile`) along with runtime assets (`tillr-run/backends`, `workflows`, `tillr/buildstamp/support-revision`, `tillr-view/web/dist`) and the delivered docs snapshot, and `via: "pack"` builds only from a directory inside the pack. A second pack declaring `fork_of: "tillr"` passes `yolo pack lint`; a host launch of it is not verified.
- **What `PATH` runs in this repository's workspace.** A pack built from Git on the host leaves `PATH` on the launch-time build until the next launch, whereas [§1](#1-goal-and-testable-end-state) and [§4](#4-what-is-left-to-build-the-source-launcher) specify a source launcher that runs newly landed `main` code on the next call with no relaunch.

Until [OQ-SH4](#OQ-SH4) is ruled and built, `yolo-packs/tillr/` keeps the mirror so other workspaces keep following every landing.

## 6. Open Questions

1. 💬 **OQ-SH4: How should tillr build from Git, and should this workspace still rebuild on command calls?**

   You said tillr should read from Git ([§5](#5-the-packs-copy-of-the-source-what-it-is-for-and-what-it-costs)). Today `yolo` builds from Git only for a fork pack, and a pack built that way keeps `PATH` on the launch build while [§4](#4-what-is-left-to-build-the-source-launcher) rebuilds on the next command.

   - **A — Add Git-branch builds to `yolo`, and keep [§4](#4-what-is-left-to-build-the-source-launcher).** Host launches build `origin/main` and drop the pack copy once `yolo` supports it; commands here run new landings without relaunching.
   - **B — Divide tillr into base and fork packs now.** Works today, but maintains two packs.
   - **C — Same as A, without [§4](#4-what-is-left-to-build-the-source-launcher).** `PATH` runs the launch build everywhere while the loop rolls; commands here wait for relaunch.

   <!-- vantage: question id=OQ-SH4 leaning="A — add direct Git-branch builds to yolo and keep Section 4's launcher: one pack with host builds for other workspaces, and no relaunch needed for commands in this workspace." -->

   _Leaning:_ A — add direct Git-branch builds to `yolo` and keep [§4](#4-what-is-left-to-build-the-source-launcher)'s launcher: one pack with host builds for other workspaces, and no relaunch needed for commands in this workspace.

   **Answer:**

   > _(empty — fill in when decided)_

## Decision Ledger

[OQ-SH2](#OQ-SH2) and `D-SH6` record the owner's dated 2026-11-20 words verbatim. Every other row (`D-SH1` through `D-SH5`, [OQ-SH1](#OQ-SH1) and [OQ-SH3](#OQ-SH3)) is a designer decision; the owner has not ruled on it and may overturn it.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| `D-SH1` | **Designer decision (overturnable by the owner).** `tillr`, `tillr-drain` and `tillr-loop` resolve sibling `tillr-*` programs beside `os.Executable()` (including staged `.tillr-schema-roll-<digest>` companions and same-digest pack cache siblings) before `PATH`, and refuse a partial bundle directory when at least one plain `tillr` / `tillr-*` sibling sits beside `os.Executable()` and the requested sibling is absent. Reason: a source-built or rolled `tillr` that falls back to `PATH` silently runs a `tillr-item` from another build. | 2026-11-13, designer | [§3](#3-mechanism-and-one-writer-rules) | Partly: `tools/tillr-view/siblings.go` resolves `tillr-drain` beside itself or by same-digest pack sibling before `PATH`; `tools/tillr-cli/main.go`, `tools/tillr-loop/loop/loop.go` and `tools/tillr-drain/main.go` still use `exec.LookPath` (Task `s1` in [the build plan](./tillr-selfhosted-build-plan.md)) |
| `D-SH2` | **Designer decision (overturnable by the owner; held on [OQ-SH4](#OQ-SH4)).** The launcher takes its source from `TILLR_SOURCE_ROOT`, else the main worktree's `tools/`, else the installed copy. Reason: it runs the trunk's code with no relaunch and keeps a linked worktree from running its own ungated edits. | 2026-11-13, designer | [§3](#3-mechanism-and-one-writer-rules), [§4](#4-what-is-left-to-build-the-source-launcher) | — (Task `s3` in [the build plan](./tillr-selfhosted-build-plan.md), awaiting [OQ-SH4](#OQ-SH4)) |
| `D-SH3` | **Designer decision (overturnable by the owner).** A failed build never falls back to an older one. The loop runs one build until it is asked to restart, and checks the new binary before giving up its place, as [the restart reference](../reference/tillr-restart.md) states. | 2026-11-13, designer | [§3](#3-mechanism-and-one-writer-rules) | Partly: `tillr-roll` leaves live binaries untouched on build/check failure; the [§4](#4-what-is-left-to-build-the-source-launcher) launcher half awaits [OQ-SH4](#OQ-SH4) |
| `D-SH4` | **Designer decision (overturnable by the owner).** Sharing a store between versions is deferred, and the read faces check the store on every read. Reason: one tree feeds every binary in the main checkout, so a strict refusal catches a stale server. | 2026-11-13, designer | [§3](#3-mechanism-and-one-writer-rules) | ✅ |
| `D-SH5` | **Designer decision (withdrawn).** This design does not order the observatory's work; the observatory's own designs do. | 2026-11-13, designer | [§7](#7-out-of-scope) | — |
| `D-SH6` | **Owner direction (2026-11-20):** `" it should jsut read from git, like pi fork does"` — deliver tillr by reading and building from what Git holds (a branch fetched and built once on the host, with the built result delivered into every workspace) rather than keeping a committed source copy under `yolo-packs/tillr/files/` via `just pack-sync`. The choice between the concrete mechanisms is open in [OQ-SH4](#OQ-SH4). | 2026-11-20, owner | [§5](#5-the-packs-copy-of-the-source-what-it-is-for-and-what-it-costs), [OQ-SH4](#OQ-SH4) | — (Task `s4` in [the build plan](./tillr-selfhosted-build-plan.md), awaiting [OQ-SH4](#OQ-SH4)) |
| OQ-SH1 | **Designer decision (overturnable by the owner), derived from owner rulings `D-RT1` and `D-RT3` in [the restart reference](../reference/tillr-restart.md#why-its-this-way).** Neither process watches for new code. Each restarts on request: the loop replaces itself in place without waiting for runs, the observatory server between two requests, and this repository files that request after a landing that touched tillr. **Rejected:** restarting whenever the tools directory changes, and pinning until a manual restart. | 2026-11-15, designer | [§2](#2-what-is-built-and-what-is-left) | ✅ |
| OQ-SH2 | **Owner ruling (Option A, 2026-11-20):** `"A — follow every landing: a stale tillr in another workspace fails silently, while the doubled history is a cost only machines pay."` Other workspaces' tillr follows every landing rather than refreshing only when someone publishes it; `D-SH6` replaces Option A's committed copy with delivery from Git ([OQ-SH4](#OQ-SH4)). | 2026-11-20, owner | [§5](#5-the-packs-copy-of-the-source-what-it-is-for-and-what-it-costs) | Partly: `StagePackMirror` and worker `just pack-sync` keep the pack copy current on every landing; Git delivery awaits [OQ-SH4](#OQ-SH4) |
| OQ-SH3 | **Designer decision (overturnable by the owner).** The front end is built by the roll command, before the Go build, whenever its inputs changed since the running build; no launcher computes a hash of it and no command-line call pays for a Node build. **Rejected:** a hash inside every launcher, and following the front end only through the dev server. Reason: [the restart reference](../reference/tillr-restart.md#the-developers-command-in-this-repository) makes one command responsible for turning the trunk into running binaries. | 2026-11-15, designer | [§2](#2-what-is-built-and-what-is-left) | Partly: `tillr-roll` (`tools/tillr-roll/roll/roll.go`) copies an already-built `web/dist` and embeds it with `-tags observatory`, and runs no Node/Vite build (Task `s2` in [the build plan](./tillr-selfhosted-build-plan.md)) |

## 7. Out of Scope

- **Sharing one store between versions**: unnecessary while every binary in the main checkout is built from `main`.
- **The observatory's screens and their order**: [observatory-redesign.md](../reference/observatory-redesign.md).
- **Restarting and the roll command**: [tillr-restart.md](../reference/tillr-restart.md).
- **Spend and burn-rate display**: iceboxed on [the tillr roadmap](../tillr/roadmap.md#icebox).
