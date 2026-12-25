---
title: "Verify the replacement programs before keep --restart stops the loop"
status: accepted
stage: DECIDED
stage-since: 2026-12-25
updated: 2026-12-25
tags:
  - tillr
  - drain
  - keeper
  - restart
  - build
  - design
summary: "tillr-drain keep --restart already builds before it stops the loop and refuses on a failed build (e4934a3a). This design covers what is left: tillr-build checks the staged programs before installing them, an interrupted build ends without touching the loop, tests pin both failures, and the reference, recipe comment and help text state the real order."
depends-on:
  - ../reference/tillr-restart.md
  - ../reference/operating-rulings.md
vantage:
  status-chip: true
---

# Verify the replacement programs before `keep --restart` stops the loop

**Status:** 2026-12-25. Nothing in this design is built. The build-first order it relies on is
already on `main`. Surveyed at `a54d5997`; the code cited here is unchanged at `8019aa97`.

> **In short.** `tillr-drain keep --restart` already builds first and stops the loop second. Four
> gaps remain. Nothing runs the new programs before the old loop is stopped, an interrupted build
> has no defined ending, no test covers a failed build, and the documentation still describes the
> old order. The fix checks the staged programs inside `just tillr-build`, before they are
> installed, and makes an interrupted build a refusal.

**Why it matters.** A program that compiles but cannot start gets through today's checks. The old
loop stops, the new one exits, and nothing drains until someone notices.

**Cost.** Each `just tillr-build` runs every new program once with `--help`. A restart also runs
one `tillr-drain loop --check`. Both happen while the old loop is still working.

**Needs your ruling:** None. The four designer's decisions ([`D-KRB1`](#D-KRB1) through
[`D-KRB4`](#D-KRB4)) are made from an operator request, and the owner may overturn any of them.

**Reads with:** the [build plan](./keep-restart-build-verification-plan.md), the
[restart reference](../reference/tillr-restart.md#tillr-drain-keep-just-tillr-keep-and-just-tillr-restart)
and the [roadmap](../roadmap.md#5-whys-structural-prevention).

## Terms

- **Loop:** the `tillr-drain loop` process that dispatches and lands work.
- **Keeper:** the `tillr-drain keep` process that starts the loop again when it exits.
- **Staged programs:** the new binaries in `tillr-build`'s temporary directory, before they are
  renamed into the installed `bin` directory.
- **Loop check:** `tillr-drain loop --check`. It validates flags, settings, policy, step programs
  and any store migration, without committing the migration or starting work.

## 1. What the tree does today

The request says `keep --restart` stops the loop and then builds. That was true until `e4934a3a`
(2026-11-26). At `a54d5997`, `RestartDrain` in
[`restart.go`](../../tools/tillr-drain/keep/restart.go) works in this order:

1. Read the policy and lane count from the running loop.
2. Run `just tillr-build`. A nonzero exit returns `build command failed`.
3. Refuse if `PATH` does not resolve to the programs just built.
4. Stop the keeper, then the loop, and wait for both to exit.
5. Start a new keeper, which starts the new loop.

| Requested behavior | State at `a54d5997` |
| :--- | :--- |
| Build before stopping | Present. `TestRestartDrainWaitsForSlowLoopExitThenBuildsAndRelaunches` asserts `build`, `stop`, `relaunch`. |
| A failed build leaves the loop running | Present in the code, with no test. `rg -n 'build command failed' tools/tillr-drain/keep/*_test.go` returned nothing on 2026-12-25. |
| A failed build leaves the installed programs alone | Present. `TestFailedBuildPreservesExistingPrograms` in [`tillr_build_test.go`](../../tests/tillr_build_test.go) covers it. |
| An interrupted build leaves the loop running | Partly. The signal ends `keep --restart` before it reaches the stop. Nothing cancels the build it started, which can go on to install programs. |
| Verify the replacements before stopping | Missing. Only their location on `PATH` is checked. |
| Handoff under one second | Not guaranteed. See [Section 4](#4-what-the-one-second-handoff-can-mean). |

The request also asks for a test that a failing build leaves the running loop alive. That test is
Go code, so the build seat writes it as task
[`krb1`](./keep-restart-build-verification-plan.md#task-krb1-pin-the-refusal-on-a-failed-build-and-correct-the-documented-restart-order).
Landing this design does not add it.

Four places still describe the old order or leave out the build: the `just tillr-restart` bullet in
the restart reference, the comment above `tillr-restart` in [`.justfile`](../../.justfile), and two
descriptions of `--restart` in [`keep.go`](../../tools/tillr-drain/keep/keep.go).

## 2. Check staged programs before installing them

`tillr-build` compiles into a temporary directory and renames the results into place once every
build succeeds. The checks go between those two steps ([`D-KRB1`](#D-KRB1)):

1. Run each staged program with `--help`. This happens on every `tillr-build`.
2. If the caller passed arguments, run the staged `tillr-drain` with them, with the staging
   directory first on `PATH`.

`keep --restart` passes the loop check, built from the arguments the new keeper will give the loop
([`D-KRB2`](#D-KRB2)). A bad policy path or an impossible store migration then fails while the old
loop is still running.

Any failure exits nonzero before the first rename, and `RestartDrain` already refuses on a nonzero
build.

The checks run before the install because the running loop starts its helpers, such as
`tillr-gate`, from the installed directory. If a rejected build were installed first, the old loop
would start using it.

`just tillr-roll` already runs the same two checks on its staged programs (`SmokeStagedPrograms`
and `CheckLoopCompatibility` in [`lifecycle.go`](../../tools/tillr-roll/roll/lifecycle.go)). A
restart does not call `tillr-roll`, because a roll may also run the test suite and requests its own
restart.

A consumer repository has no build step, so nothing changes there.

## 3. An interrupted build is a refusal

While the build runs, `keep --restart` catches `SIGINT`, `SIGTERM` and `SIGHUP`
([`D-KRB3`](#D-KRB3)). On any of them it:

1. Stops the build and everything the build started.
2. Reports that the build was interrupted and the running loop was not stopped.
3. Exits nonzero without signaling the keeper or the loop.

The renames themselves ignore those signals, so an interruption cannot leave a mix of old and new
programs. If the signal arrives during the renames, the new programs are installed and the restart
is still refused.

Signal handling returns to normal once the build step ends. The request covers interruptions during
the build only, so an interruption between stopping the old loop and starting the new keeper
behaves as it does today.

## 4. What the one-second handoff can mean

The request asks for a stop-to-start handoff under one second. It has two parts:

- **From the stop request to the old loop's exit.** This has no upper bound. `Loop.Run` cancels its
  work, then joins its running steps and judging workers with no timeout
  ([`loop.go`](../../tools/tillr-drain/drain/loop.go)). `RestartDrain` waits for as long as that takes.
- **From the old loop's exit to the new keeper's start.** No build or check runs here, only a
  process scan, one store write and a process launch.

This design keeps the first part unbounded and keeps slow work out of the second
([`D-KRB4`](#D-KRB4)). The request's "<1s" is therefore read as "no build or check between the stop
and the start", not as a time limit that a test enforces. Killing the loop after one second would meet the number, but it would cut off
the cleanup that `Loop.Run` waits for and could leave leases held by a dead process.

An operator who only needs new programs can use `tillr-drain restart`. It replaces the loop in
place, under the owner's ruling recorded as `D-RT3` in the
[restart reference](../reference/tillr-restart.md#why-its-this-way). `keep --restart` is for
replacing the keeper or changing the loop's arguments.

## 5. Done when

- A failed build, `--help` run or loop check leaves the keeper, the loop and the installed programs
  as they were.
- An interrupted build leaves the keeper and the loop running, and no build process behind.
- Tests cover a failed build and an interrupted build with a live stand-in loop, and a rejected
  staged program with the real recipe.
- The reference, the recipe comment and the help text all say that the build comes first.

## Why there are no open questions

[Operating ruling Section 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents)
reserves open questions for real policy calls. The request sets the order and the failure behavior.
`D-RT5` in the restart reference already requires a loop check before a running loop is replaced in
place, and this design applies the same rule to `keep --restart`.

## Decision Ledger

| ID | Decision | Date and author | Where | Open? |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-KRB1"></a>D-KRB1 | **Designer's decision, from an operator request; the owner may overturn it.** `tillr-build` checks staged programs before the first rename. **Rejected:** checking after the install, which lets the running loop use a rejected build; calling `tillr-roll`, which may run tests and requests its own restart. | 2026-12-25, designer | [Section 2](#2-check-staged-programs-before-installing-them) | No |
| <a id="D-KRB2"></a>D-KRB2 | **Designer's decision, from an operator request; the owner may overturn it.** `keep --restart` passes the loop check to `tillr-build` as arguments, composed by `LoopCommand` from the resolved restart arguments. **Rejected:** a second, separately maintained argument list, which could pass a check the real launch fails. | 2026-12-25, designer | [Section 2](#2-check-staged-programs-before-installing-them) | No |
| <a id="D-KRB3"></a>D-KRB3 | **Designer's decision, from an operator request; the owner may overturn it.** An interrupted build stops its own processes and refuses the restart. **Rejected:** leaving the build running after its caller has gone, which can install programs after the operator canceled. | 2026-12-25, designer | [Section 3](#3-an-interrupted-build-is-a-refusal) | No |
| <a id="D-KRB4"></a>D-KRB4 | **Designer's decision, from an operator request; the owner may overturn it.** No build or check runs between the stop and the start, and the wait for the old loop to exit stays unbounded. **Rejected:** killing the loop after one second, which cuts off its cleanup. | 2026-12-25, designer | [Section 4](#4-what-the-one-second-handoff-can-mean) | No |
