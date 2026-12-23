---
title: "Portable domain packs - implementation plan"
author: "Agent"
date: 2026-12-08
updated: 2026-12-23
status: accepted
stage: DECIDED
planning-actions: none
depends-on:
  - portable-domain-packs.md
  - declarative-domain-policy.md
  - declarative-review-loops.md
  - declarative-escalation-ladders.md
  - tillr-core-and-git-landing.md
tags: [tillr, design, plan, packs, overrides, credentials, chart]
summary: "Reconciled on 2026-12-22: pack resolution, locking, cache verification, namespaces, patches, and secret-by-pointer primitives have landed. Three remaining sequential tasks wire the CLI/domainpolicy consumer, implement D-PDP5 gate loading, and bind the git-lean charter bundle plus a complete non-Git chart proof."
vantage:
  status-chip: true
---

# Portable domain packs - implementation plan

**Design:** [`portable-domain-packs.md`](./portable-domain-packs.md)
**Tree surveyed at:** 2026-12-22 (`3537bed9`)

All five designer decisions ([`D-PDP1`](./portable-domain-packs.md#D-PDP1)–[`D-PDP5`](./portable-domain-packs.md#D-PDP5)) are settled and owner-overturnable; no open question blocks build. This plan retires the original `pdp-1` through `pdp-3` slices because their work has landed. Their successor task IDs are fresh so completed work is not redispatched.

## Ground truth on HEAD

- **`tools/tillr/pack` is built.** `6e547fb1` added strict manifest/lock/source validation, `82d6cd84` added read-only content-addressed resolution and cache verification, and `0396a68d` added explicit `Sync` / `Lock` materialization with local bare-Git tests.
- **Namespacing and no-fork patches are built.** `09615834` landed binding-qualified items, depth-ordered defaults and patches, dangling-target checks, strict-attestation behavior, and the seat-policy boundary ([`D-PDP1`](./portable-domain-packs.md#D-PDP1)).
- **Secret-by-pointer primitives are built.** `192ccaf1` landed `tools/tillr/pack/cred`: strict `credentials.toml`, `0600` enforcement, env/file/helper pointers, literal-secret refusal, ambient secret scrubbing, helper bounds, and redaction. These primitives are not yet injected through real pack commands and hooks end to end.
- **The CLI and consumer bridge are not built.** `tools/tillr-cli` exposes `policy check`, but no `pack` or `credential` noun. `tools/tillr/domainpolicy/compile.go` still has a separate builtin/manifest loader, so it does not consume `pack.Resolve` and its full transitive closure, tree digests, check items, or credential requirements.
- **Gate loading is not built.** Directory-mode `tillr-gate` does not merge `EffectivePolicy` pack checks or apply [`D-PDP5`](./portable-domain-packs.md#D-PDP5). Pre-generated registry files must remain sealed and bypass pack loading.
- **`git-lean` is the only Git landing charter.** The 2026-12-17 owner ruling in [`tillr-core-and-git-landing.md`](./tillr-core-and-git-landing.md#86-owner-ruling-2026-12-17-git-lean-is-the-sole-charter) retires `git-landing`. The active charter and its workflows already live in repo/XDG/built-in charter bundles, including [`tools/tillr/definition/builtin/git-lean/`](../../tools/tillr/definition/builtin/git-lean/). A policy pack must bind to that substrate rather than create a duplicate charter definition.
- **A small `chart` fixture exists, but it is not the completion proof.** `tools/tillr-drain/chart_fixture_test.go` proves a custom non-Git charter, policy snapshot, and drain pass without `.git`; it does not exercise `pack.Resolve`, lockfile SHA pinning, pack commands, a P1 check loop, P2 escalation, `credentials.toml` injection, or failure-log redaction.

## Map and traps

- **One charter source:** Keep repo, `TILLR_CHARTER_PATH`, XDG, and embedded charter discovery authoritative. The policy pack may reference `git-lean` and portable assets, but must not copy `definition.json` into a second default location.
- **Zero silent network fetches ([`D-PDP3`](./portable-domain-packs.md#D-PDP3)):** Only explicit `pack sync` / `pack lock` may invoke `git`; `check`, `resolve`, drain, and gate remain cache-only and read-only.
- **Atomic cache:** Extracted trees stay under `$XDG_CACHE_HOME/tillr/packs/<tree_sha256>` or an injected durable root, never `/tmp`, and install by sibling-temp rename.
- **Seat and secret sovereignty ([`D-PDP1`](./portable-domain-packs.md#D-PDP1), [`D-PDP2`](./portable-domain-packs.md#D-PDP2)):** Packs name capability seats, never backend/model/quota policy. Pack hooks receive only declared credentials in a scrubbed environment, and captured failures pass through the credential redactor.
- **Core boundary:** No core branch may compare the active pack name to `git-lean` or `chart`; no new domain Go belongs in `tools/tillr-drain/drain/`.
- **Verification shape:** Use named focused tests. Whole-suite regression runs remain landing-gate work. Run `just format` and `just pack-sync` whenever `tools/tillr*` changes.

## Tasks

### Task pdp-r1: Expose pack/credential faces and make domain policy consume `pack.Resolve`

Add built-in `pack` (`sync`, `lock`, `check [--strict]`, `resolve --json`) and `credential` (`add`) nouns to `tools/tillr-cli` (registering them in `nouns` and `run` in `tools/tillr-cli/main.go`, plus command metadata in `tillrSchema` in `tools/tillr-cli/discovery.go`). Export a shared embedded-builtin registration helper from `tools/tillr/domainpolicy` (deriving the builtin pack name dynamically from `builtin/default/pack.toml` so `TestBoundaryCorePackages` in `tools/tillr/domainpolicy/boundary_test.go` stays free of pack-name literals) and pass `pack.WithBuiltinFS` from both `domainpolicy.Compile` and every `tools/tillr-cli` `pack`/`credential` face so `builtin://git-lean` imports resolve identically everywhere. Replace `domainpolicy.Compile`'s bespoke import loader with read-only `tools/tillr/pack.Resolve` using an explicit opt-in repository-root `pack.Option` that allows non-pack directories (`tools/`, `docs/`, `src/`, etc.) at the root checkout and scopes root `TreeSHA256` hashing to `pack.toml` plus existing `pack.ReservedDirs()` while keeping default standalone `pack.Resolve`/`Check`/`Sync`/`Lock` and every imported pack under strict `ValidatePackDir`/`ValidatePackFS` validation. Preserve `domainpolicy.Compile`'s immutable `Snapshot` contract, existing `domainpolicy.Option` validator hooks, unrelated root `pack.toml` handling (`TestCompileIgnoresUnrelatedRootPackTomlWithoutPackTable`), and zero-config `git-lean` fallback while exposing resolved checks (`EffectivePolicy.Checks()` / `Snapshot.Checks`) and required credential slots (`EffectivePolicy.RequiredCredentials()` / `Snapshot.RequiredCredentials`). Run `just format` and `just pack-sync`, and do not commit compiled binaries.

- **After:** none
- **Seat:** `build`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `tillr pack {sync,lock,check,resolve}` are registered built-in faces (accepting `--dir` defaulting to `.`, optional `--cache-dir`, and `--credentials` / `--strict` on `check` and `resolve`) that register the shared embedded `builtin://git-lean` filesystem via `pack.WithBuiltinFS` and invoke the matching `tools/tillr/pack` operation. `pack resolve --json` emits deterministic `pack.ResolvedGraph` JSON. Both `pack check` and `pack resolve` validate `credentials.toml` via `cred.Load` whenever `--credentials <path>` is passed (must exist) or `<dir>/credentials.toml` is present. Validation is structural and side-effect free: it checks mode, TOML/schema, pointer type, argv/timeout syntax, and literal-secret absence without reading the target of an `env:`, `file:`, or `helper` pointer, invoking a helper, or emitting a secret. Invalid flags, lock, cache, patch, unknown-key, diamond, or literal-secret input (in pack files or `credentials.toml`) exits `2` (`record.ExitUsage`) with empty stdout; `Resolve` and `Check` perform no network or cache writes. Focused CLI tests cover all four faces, `builtin://git-lean` imports, both implicit and explicit credential files, and literal-secret refusal plus non-dereference of a valid pointer on both `check` and `resolve`.
  - **c2:** `tillr credential add` (`--dir` defaulting to `.`, `--file` defaulting to `<dir>/credentials.toml`, `--slot`, `--source`, repeatable `--argv` for `source = "helper"`, optional `--helper-timeout`) resolves the pack closure with the shared embedded builtin filesystem registered, collects declared `requires_credentials` across root and imported manifests, refuses undeclared slots, and delegates to `cred.AddPointer` to write a strict pointer-only `credentials.toml` with mode `0600` while refusing literal secrets and invalid pointer types with exit `2`. Adding a pointer performs no pointer dereference and never runs a helper. Focused CLI tests cover `0600` creation, `builtin://git-lean`-importing packs, valid-but-unavailable pointers, and every refusal case.
  - **c3:** `domainpolicy.Compile` uses read-only `pack.Resolve` (with the repository-root opt-in option and shared embedded builtin registration) for local, builtin, and locked remote imports while keeping strict reserved-directory validation on all imported packs, preserving existing validator hooks, unrelated `pack.toml` / implicit-manifest compatibility, and zero-config embedded `git-lean` fallback, and refusing malformed configured packs with no partial fallback. `EffectivePolicy` and `Snapshot` expose resolved patched checks (`Checks()`) and deduplicated sorted required credential slots (`RequiredCredentials()`), and `cloneSnapshot` recursively deep-copies every mutable field including each `CompiledCheck`'s `Fields` map and nested collections. Focused `domainpolicy` tests cover local/builtin/locked-remote resolution, repository-root non-pack directory coexistence, imported-pack strict-directory refusal, snapshot deep-copy immutability on `Checks().Fields`, zero-config fallback, and malformed-pack refusal.

### Task pdp-r2: Wire read-only pack checks into directory-mode gate under `D-PDP5`

Implement [`D-PDP5`](./portable-domain-packs.md#D-PDP5) in `tillr-gate`: directory-mode planning and checks merge enabled effective pack checks with repository check declarations, while a pre-generated registry remains sealed. Enforce binding-qualified IDs, duplicate refusal, strict schema validation before disabled filtering, post-patch digest binding, and the fast/heavy/live timeout rules.

- **After:** pdp-r1
- **Seat:** `build`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `checks` and `plan --registry <directory>` call `domainpolicy.Compile` read-only and never fetch or write the pack cache; `plan --registry <file>` loads the sealed registry without pack compilation.
  - **c2:** Root pack checks keep bare IDs, imported checks use binding-qualified IDs, and duplicate effective IDs refuse the plan while naming both sources. Pack checks are validated before `enabled = false` filtering; disabled required organization checks are refused in strict mode.
  - **c3:** Post-patch canonical bytes bind declaration and registry digests. Heavy/live timeout overrides and default timeouts follow the settled tier contract. The resolver adjusts default application so a pack-wide default timeout may coexist with a fast check and leaves it unchanged, while an explicit timeout patch on a fast check is refused with an actionable error rather than truncated or hidden. Focused tests distinguish the accepted default/skipped case from the refused explicit-patch case.

### Task pdp-r3: Bind the `git-lean` policy pack to the charter bundle and prove complete `chart` portability

Connect the embedded default policy pack to the existing `git-lean` charter bundle without duplicating its definition or workflows. Expand the non-Git fixture into the full `chart` end-to-end proof for locked resolution, P1 check outcome handling, P2 escalation, hook completion, credential injection/scrubbing/redaction, and settle this design and plan to `stage: BUILT` only after that proof passes.

- **After:** pdp-r2
- **Seat:** `build`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Zero-config repositories resolve the embedded `git-lean` policy while charter/workflow discovery continues to use the existing repo/XDG/built-in charter bundle. No `git-landing` compatibility pack or duplicate default `definition.json` is introduced, and source-boundary tests reject pack-name branches in core consumers.
  - **c2:** A temp directory with no `.git` carries a `chart` charter bundle, `pack.toml` plus `packs.lock`, check loop, escalation ladder, check/watch assets, and `0600` `credentials.toml`. The test proves deterministic `pack resolve --json`, drives queue -> P1 check -> P2 escalation -> `chart-hook` completion, injects only declared credentials, strips ambient secret variables, and redacts a simulated failure.
  - **c3:** [`portable-domain-packs.md`](./portable-domain-packs.md) and this plan are updated to `stage: BUILT` with accurate Decision Ledger statuses and `uvx vantage-check docs/design/portable-domain-packs.md docs/design/portable-domain-packs-plan.md` exits `0`.
