# roll_lifecycle

Binary roller lifecycle in tools/tillr-roll/roll. Governs the phased
progression from pre-install store build-fact lookup through clean git
checkout, module verification, binary compilation, smoke checks, loop
compatibility check, schema-roll staging or live installation, watch
retirement, restart confirmation, and failure reporting.

## State Diagram

```mermaid
stateDiagram-v2
    [*] --> initialized
    state "awaiting_restart (wait: owner=roller, timeout=5s)" as awaiting_restart
    note right of failed
        held
    end note
    initialized --> store_checked: check_store
    store_checked --> checked_out: checkout
    checked_out --> verified: verify [SkipVerification]
    checked_out --> verified: verify [ShouldVerify]
    verified --> built: build
    built --> smoked: smoke
    smoked --> loop_checked: check_loop
    loop_checked --> schema_staged: apply_install [NeedsSchemaRoll]
    loop_checked --> installed: apply_install [NeedsStandardInstall]
    schema_staged --> rolled: finalize_roll [NoRestartRequested]
    schema_staged --> awaiting_restart: request_restart [RestartRequested]
    installed --> rolled: finalize_roll [NoRestartRequested]
    installed --> awaiting_restart: request_restart [RestartRequested]
    awaiting_restart --> rolled: confirm_restart [RestartReportPassed]
    awaiting_restart --> failed: confirm_restart [RestartReportFailed]
    initialized --> failed: fail
    store_checked --> failed: fail
    checked_out --> failed: fail
    verified --> failed: fail
    built --> failed: fail
    smoked --> failed: fail
    loop_checked --> failed: fail
    schema_staged --> failed: fail
    installed --> failed: fail
    awaiting_restart --> failed: fail
    awaiting_restart --> failed: timeout (5s)
    rolled --> [*]
    failed --> [*]
```

## States

| State | Role | Owner | Timeout / Escalate | Rationale |
| :--- | :--- | :--- | :--- | :--- |
| `initialized` | initial | - | - | Commit roll initialized with target root, live bin directory, tip commit, and store path. |
| `store_checked` | normal | - | - | Initial drain.build-started facts have been read from the store for the running drain and view roles. |
| `checked_out` | normal | - | - | Clean shared git clone has been checked out at the target commit with any prebuilt web/dist copied. |
| `verified` | normal | - | - | Unproved changed modules have passed tests, or verification was skipped because `TILLR_ROLL_VERIFICATION=after-merge` indicated tests already passed after merge. |
| `built` | normal | - | - | All managed tillr binaries (and web assets when present) have been compiled into the staging directory. |
| `smoked` | normal | - | - | Every staged binary has passed its --help smoke check. |
| `loop_checked` | normal | - | - | Staged tillr-drain loop --check --json has run, fresh store build facts have been read, and schema-roll necessity is known. |
| `schema_staged` | normal | - | - | Schema-roll sibling binaries are staged in live/.tillr-schema-roll-<digest> and live/tillr-drain has been replaced atomically. |
| `installed` | normal | - | - | All staged binaries are installed in live/, tillr-watch has been moved aside when absent from the commit, and tillr-roll.commit is stamped. |
| `awaiting_restart` | wait | roller | `5s` -> `failed` | Role restarts have been requested (sequentially for schema-roll or in parallel for standard install) and the roller is polling build-facts for confirmation up to the 5s deadline. |
| `rolled` | terminal | - | - | Commit roll completed with status 0, report printed, and any pending watch retirement published or committed. |
| `failed` | terminal, held | - | - | Commit roll failed at a named step or restart report check; live binaries and watch retirement backup are preserved and RollFailedError is returned. |

## Transitions

### pre_install_verification

Loads baseline build facts from the store, creates a clean detached
checkout at tip, and runs module tests unless after-merge verification
already proved the commit.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `initialized` | `check_store(Store)` | - | - | `CheckStoreFacts` -> `{RolesLoaded}` | `store_checked` | `roller` | `InstallCommit in tools/tillr-roll/roll/roll.go` |
| `store_checked` | `checkout(Root, Tip, WorkDir)` | - | - | `CheckoutCleanSource` -> `{SourceDir}` | `checked_out` | `roller` | `InstallCommit in tools/tillr-roll/roll/roll.go` |
| `checked_out` | `verify(Root, SourceDir, WorkDir, Tip, Store, AfterMerge)` | `SkipVerification` | - | - | `verified` | `roller` | `InstallCommit in tools/tillr-roll/roll/roll.go` |
| `checked_out` | `verify(Root, SourceDir, WorkDir, Tip, Store, AfterMerge)` | `ShouldVerify` | - | `VerifyCommitModules` -> `{Verified}` | `verified` | `roller` | `InstallCommit in tools/tillr-roll/roll/roll.go` |

### build_and_compatibility

Builds all managed binaries into a temporary staging directory, smoke-tests
each binary with --help, and checks store schema compatibility via the
staged `tillr-drain loop --check --json` command.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `verified` | `build(Root, SourceDir, StageDir, Tip)` | - | - | `BuildStagedPrograms` -> `{ProgramCount, HasWatch}` | `built` | `roller` | `InstallCommit in tools/tillr-roll/roll/roll.go` |
| `built` | `smoke(ProgramCount)` | - | - | `SmokeStagedPrograms` -> `{Smoked}` | `smoked` | `roller` | `InstallCommit in tools/tillr-roll/roll/roll.go` |
| `smoked` | `check_loop(SourceDir, StageDir, Store)` | - | - | `CheckLoopCompatibility` -> `{SchemaRoll}` | `loop_checked` | `roller` | `InstallCommit in tools/tillr-roll/roll/roll.go` |

### install_and_staging

Branches between staging a schema-roll (atomically replacing tillr-drain
and deferring sibling install and watch retirement) and installing all
binaries directly into the live bin directory.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `loop_checked` | `apply_install(StageDir, LiveDir, Tip, Store, SchemaRoll, HasWatch)` | `NeedsSchemaRoll` | - | `StageSchemaRollInstall` -> `{RetireAfter}` | `schema_staged` | `roller` | `InstallCommit in tools/tillr-roll/roll/roll.go` |
| `loop_checked` | `apply_install(StageDir, LiveDir, Tip, Store, SchemaRoll, HasWatch)` | `NeedsStandardInstall` | - | `ApplyStandardInstall` -> `{RetireAfter}` | `installed` | `roller` | `InstallCommit in tools/tillr-roll/roll/roll.go` |

### restart_and_completion

Either completes immediately when --no-request is set, or requests role
restarts (drain then view on schema-roll; parallel on standard install)
and polls build-facts up to the 5s deadline before reporting and settling
watch retirement.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `schema_staged` | `finalize_roll(NoRequest, LiveDir, Tip, RetireAfter)` | `NoRestartRequested` | - | `FinalizeNoRestart` -> `{Status}` | `rolled` | `roller` | `InstallCommit in tools/tillr-roll/roll/roll.go` |
| `schema_staged` | `request_restart(NoRequest, LiveDir, Root, SchemaRoll)` | `RestartRequested` | - | `RequestSchemaRollRestarts` -> `{DrainAnswer, ViewAnswer}` | `awaiting_restart` | `roller` | `InstallCommit in tools/tillr-roll/roll/roll.go` |
| `installed` | `finalize_roll(NoRequest, LiveDir, Tip, RetireAfter)` | `NoRestartRequested` | - | `FinalizeNoRestart` -> `{Status}` | `rolled` | `roller` | `InstallCommit in tools/tillr-roll/roll/roll.go` |
| `installed` | `request_restart(NoRequest, LiveDir, Root, SchemaRoll)` | `RestartRequested` | - | `RequestStandardRestarts` -> `{DrainAnswer, ViewAnswer}` | `awaiting_restart` | `roller` | `InstallCommit in tools/tillr-roll/roll/roll.go` |
| `awaiting_restart` | `confirm_restart(Store, LiveDir, Root, Tip, RetireAfter)` | `RestartReportPassed` | - | `FinalizeRestartSuccess` -> `{Status}` | `rolled` | `roller` | `InstallCommit in tools/tillr-roll/roll/roll.go` |
| `awaiting_restart` | `confirm_restart(Store, LiveDir, Root, Tip, RetireAfter)` | `RestartReportFailed` | - | `FailRestartReport` -> `{Status}` | `failed` | `roller` | `InstallCommit in tools/tillr-roll/roll/roll.go` |

### failure_handling

Any failure in a non-terminal phase routes to the terminal failed state,
preserving live binaries and watch retirement backups while capturing the
failing step and detail for RollFailedError reporting.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `initialized` | `fail(Step, Detail)` | - | - | `CaptureRollFailure` -> `{Step, Detail}` | `failed` | `roller` | `InstallCommit in tools/tillr-roll/roll/roll.go` |
| `store_checked` | `fail(Step, Detail)` | - | - | `CaptureRollFailure` -> `{Step, Detail}` | `failed` | `roller` | `InstallCommit in tools/tillr-roll/roll/roll.go` |
| `checked_out` | `fail(Step, Detail)` | - | - | `CaptureRollFailure` -> `{Step, Detail}` | `failed` | `roller` | `InstallCommit in tools/tillr-roll/roll/roll.go` |
| `verified` | `fail(Step, Detail)` | - | - | `CaptureRollFailure` -> `{Step, Detail}` | `failed` | `roller` | `InstallCommit in tools/tillr-roll/roll/roll.go` |
| `built` | `fail(Step, Detail)` | - | - | `CaptureRollFailure` -> `{Step, Detail}` | `failed` | `roller` | `InstallCommit in tools/tillr-roll/roll/roll.go` |
| `smoked` | `fail(Step, Detail)` | - | - | `CaptureRollFailure` -> `{Step, Detail}` | `failed` | `roller` | `InstallCommit in tools/tillr-roll/roll/roll.go` |
| `loop_checked` | `fail(Step, Detail)` | - | - | `CaptureRollFailure` -> `{Step, Detail}` | `failed` | `roller` | `InstallCommit in tools/tillr-roll/roll/roll.go` |
| `schema_staged` | `fail(Step, Detail)` | - | - | `CaptureRollFailure` -> `{Step, Detail}` | `failed` | `roller` | `InstallCommit in tools/tillr-roll/roll/roll.go` |
| `installed` | `fail(Step, Detail)` | - | - | `CaptureRollFailure` -> `{Step, Detail}` | `failed` | `roller` | `InstallCommit in tools/tillr-roll/roll/roll.go` |
| `awaiting_restart` | `fail(Step, Detail)` | - | - | `CaptureRollFailure` -> `{Step, Detail}` | `failed` | `roller` | `InstallCommit in tools/tillr-roll/roll/roll.go` |
