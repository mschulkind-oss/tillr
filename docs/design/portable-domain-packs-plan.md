---
title: "Portable domain packs - implementation plan"
author: "Agent"
date: 2026-12-08
updated: 2026-12-22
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

Add `pack sync`, `pack lock`, `pack check [--strict]`, `pack resolve --json`, and `credential add` to `tools/tillr-cli`. Replace `domainpolicy.Compile`'s bespoke import loader with the read-only `tools/tillr/pack` resolver, preserving its immutable `Snapshot` contract and zero-config `git-lean` fallback while exposing resolved checks and credential requirements to consumers. Run `just format` and `just pack-sync`.

- **After:** none
- **Seat:** `build`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Every pack face invokes the matching `tools/tillr/pack` operation, `resolve --json` emits deterministic graph/tree/item data, and invalid lock, cache, patch, unknown-key, diamond, or literal-secret input exits `2`; `Resolve` and `Check` perform no network or cache writes.
  - **c2:** `credential add` writes a strict pointer-only `credentials.toml` with mode `0600` and refuses literal secrets, invalid pointer types, and undeclared credential slots.
  - **c3:** `domainpolicy.Compile` uses `pack.Resolve` for local, builtin, and locked remote imports; its `EffectivePolicy` includes resolved loops, escalation handlers, check items, and required credential slots. Zero-config compilation still resolves the embedded `git-lean` policy; a malformed configured pack has no partial fallback.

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
