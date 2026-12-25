---
title: "Verify the replacement programs before keep --restart stops the loop - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-25
planning-actions: none
depends-on:
  - keep-restart-build-verification.md
summary: "Two build tasks. krb1 pins the existing refusal on a failed build with a live-loop test and corrects four stale descriptions. krb2 checks staged programs before tillr-build installs them and makes an interrupted build a refusal."
---

# Implementation plan: verify the replacement programs before `keep --restart` stops the loop

**Design:** [`keep-restart-build-verification.md`](./keep-restart-build-verification.md)
**Tree surveyed at:** `a54d5997` (2026-12-25); the code cited here is unchanged at `8019aa97`

## Ground truth on HEAD (`a54d5997`)

- `RestartDrain` in [`restart.go`](../../tools/tillr-drain/keep/restart.go) already runs the build
  and `checkPathMatchesBuilt` before `stopKeeperFn`. Do not reorder it.
- `defaultRunCmd` in the same file runs the build with a plain `exec.Command`. It has no context,
  and the build shares the caller's process group.
- The `tillr-build` recipe in [`.justfile`](../../.justfile) takes no arguments. It builds into
  `$work/bin`, then renames each program into the installed `bin` directory (`$out`).
- `LoopCommand` in [`keep.go`](../../tools/tillr-drain/keep/keep.go) composes the loop's arguments,
  including the default `--gate`, `--land` and `--verdict`. Its first element is the program name.
- `SmokeStagedPrograms` and `CheckLoopCompatibility` in
  [`lifecycle.go`](../../tools/tillr-roll/roll/lifecycle.go) are the existing examples of both checks.
- `TestRestartRefusesBeforeStoppingWhenPathDoesNotResolveBuiltBinaries` in
  [`keep_test.go`](../../tools/tillr-drain/keep/keep_test.go) starts a real keeper and a stand-in
  loop, then asserts that both survive a refusal. Reuse its keeper and stand-in loop, but not its
  call to `just`.

## Map and traps

- **A lane refuses `just tillr-build` and `just tillr-restart`.** On 2026-12-25 the lane's `just`
  shim refused both, so `TestRestartRefusesBeforeStoppingWhenPathDoesNotResolveBuiltBinaries` and
  `TestFailedBuildPreservesExistingPrograms` failed in the lane on unmodified code. A failed-build
  test that goes through `just` would pass in a lane for the wrong reason. Call `RestartDrain` with
  `RestartOpts.BuildCmd` set to a real failing command, and assert that command's own error text.
- **Recipe tests need a run outside a lane.** The new tests in
  [`tillr_build_test.go`](../../tests/tillr_build_test.go) call `just tillr-build`. The heavy
  gate check [`tillr-docs`](../../tools/gate/checks/tillr-docs.json) runs that whole file. Name the
  check in the commit body, and do not work around the shim.
- **The `krb1` test passes on unmodified code.** It pins existing behavior. Show that it can fail by
  moving the build below the stop temporarily, and say so in the commit body.
- **Injected builds stay as they are.** When a test sets `RestartOpts.BuildCmd`, do not append the
  loop check to it.
- **Match the keeper's environment.** The keeper removes `TILLR_LAUNCHER` and `TILLR_INSTALL_ROOT`
  when it launches the installed loop. Remove them for the staged check too, or the check may
  resolve a different installation.
- **The check runs against the live store** while the old loop holds it. It must stay a `--check`
  run, which does not commit a migration.
- **An older checkout's recipe takes no arguments.** `just` then refuses the extra ones, and the
  restart is refused before anything stops. That is the intended result.
- **Raw kills are forbidden.** Stop the build's process group through
  [`procgroup`](../../tools/tillr/procgroup/), and signal test processes through `proctest`
  ([rule](./forbid-raw-kill-outside-procgroup.md)).
- **Signals after the build are out of scope.** Restore default handling before the keeper is
  stopped ([Section 3](./keep-restart-build-verification.md#3-an-interrupted-build-is-a-refusal)).
- **Pack mirror:** run `just format` and `just pack-sync` before committing, and commit the mirror
  in the same commit.

## Tasks

### Task krb1: Pin the refusal on a failed build and correct the documented restart order

Cover the behavior that already exists, and make every description match it. The request asks for a
test that a failing build leaves the running loop alive, and this task delivers it:

1. In [`keep_test.go`](../../tools/tillr-drain/keep/keep_test.go), add a test whose name starts with
   `TestRestartDrain`. It starts a real keeper and a stand-in loop, then calls `RestartDrain` with a
   `BuildCmd` that prints a known error and exits nonzero. Assert that the returned error carries
   that text, that the same keeper and loop processes are still running, and that the output has no
   stop message.
2. Correct the `just tillr-restart` bullet in
   [`tillr-restart.md`](../reference/tillr-restart.md#tillr-drain-keep-just-tillr-keep-and-just-tillr-restart),
   the comment above `tillr-restart` in [`.justfile`](../../.justfile), and both descriptions of
   `--restart` in [`keep.go`](../../tools/tillr-drain/keep/keep.go). Each should say that a source
   checkout builds first, and that a failed build stops nothing.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go test -C tools/tillr-drain ./keep -run 'TestRestartDrain' && uvx vantage-check docs/reference/tillr-restart.md && just pack-sync-test`
- **Criteria:**
  - **c1:** A test in `tools/tillr-drain/keep` calls `RestartDrain` with a build command that exits nonzero, and asserts that the command's error is returned with the original keeper and loop processes still running.
  - **c2:** The commit body states that the new test was seen to fail with the build temporarily moved after the stop.
  - **c3:** `docs/reference/tillr-restart.md`, the `.justfile` comment above `tillr-restart`, and both `--restart` descriptions in `keep.go` say the build runs before anything is stopped.

### Task krb2: Check staged programs before installing them, and refuse when the build is interrupted

Implement [`D-KRB1`](./keep-restart-build-verification.md#D-KRB1) through
[`D-KRB4`](./keep-restart-build-verification.md#D-KRB4):

1. In [`.justfile`](../../.justfile), let `tillr-build` accept positional arguments. After every
   program is built and before the first rename, run each staged program with `--help`. If arguments
   were given, run the staged `tillr-drain` with them, with `$work/bin` first on `PATH`. A failure
   names the program and exits nonzero.
2. In the same recipe, ignore `HUP`, `INT` and `TERM` from the first rename to the last.
3. In [`restart.go`](../../tools/tillr-drain/keep/restart.go), append the loop check to the default
   build command: `LoopCommand` for the resolved restart arguments, without the program name, plus
   `--check`.
4. Run the build in its own process group. On `SIGINT`, `SIGTERM` or `SIGHUP`, stop that group, wait
   for it, and return an error saying that the build was interrupted and the running loop was not
   stopped. Check for an interruption again after a successful build, before stopping the keeper.
5. Add tests to [`tillr_build_test.go`](../../tests/tillr_build_test.go) for a staged program whose
   `--help` fails and for a failing loop check. Both must leave the installed programs unchanged.
6. Add tests to [`keep_test.go`](../../tools/tillr-drain/keep/keep_test.go), with names starting
   `TestRestartDrain`:
   - One records the default build command through `RunCmdFn` and asserts the loop check arguments.
   - One sends `SIGTERM` to a helper process during an injected build, and asserts that the keeper
     and the loop are still running and the build is not. Have the build signal that it has started
     through a file instead of a sleep.
   - Extend the existing order test so no build or check runs between the stop and the relaunch.
7. Describe the staged checks and the interruption behavior in
   [`tillr-restart.md`](../reference/tillr-restart.md).

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** `krb1`
- **Waits on questions:** none
- **Verify:** `go test -C tools/tillr-drain ./keep -run 'TestRestartDrain' && uvx vantage-check docs/reference/tillr-restart.md && just pack-sync-test`
- **Criteria:**
  - **c1:** `just tillr-build` runs every staged program with `--help` before the first rename, and a failing program leaves every installed program unchanged.
  - **c2:** `keep --restart` in a source checkout has the staged `tillr-drain` run `loop --check` with the arguments the new keeper will use. A failing check makes `tillr-build` exit nonzero with the installed programs unchanged, so the restart is refused before anything stops.
  - **c3:** `SIGTERM` to `keep --restart` during the build exits nonzero, leaves the original keeper and loop running, and leaves no build process running.
  - **c4:** A test asserts that no build or check command runs between stopping the old loop and starting the new keeper.
  - **c5:** `docs/reference/tillr-restart.md` describes the staged checks and what happens when the build is interrupted.
  - **c6:** The commit body names `tillr-docs` as the gate check that runs `tests/tillr_build_test.go`, because a lane cannot run it.
