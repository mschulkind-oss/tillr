---
title: "Portable domain packs, lockfile SHA pinning, no-fork overrides, and secret-by-pointer credentials"
author: "Agent"
date: 2026-12-06
updated: 2026-12-23
status: accepted
stage: DECIDED
next: "Finish CLI/domainpolicy/gate wiring, bind the embedded git-lean policy pack to the existing charter bundle without duplication, and prove the complete non-Git chart path per portable-domain-packs-plan.md."
depends-on:
  - declarative-domain-policy.md
  - declarative-review-loops.md
  - declarative-escalation-ladders.md
  - tillr-core-and-git-landing.md
tags: [tillr, design, packs, overrides, credentials, gascity-borrowing, chart]
summary: "P3 sub-design: strict lockfile-pinned domain packs provide transitive SHA resolution, namespaced no-fork overrides, and secret-by-pointer credentials. The pack package, resolver, cache, patches, and credential substrate are built; CLI/domainpolicy/gate integration and full git-lean/chart bundle proof remain."
vantage:
  status-chip: true
---

# Package charters, loops, ladders, and checks into SHA-pinned domain packs with no-fork overrides

**Status:** Reconciled 2026-12-22. The strict pack resolver, SHA-256/commit verifier, transitive cache, binding namespaces, patches, literal-secret refusal, credential pointer loader, environment scrubbing, and redaction are built in `tools/tillr/pack`. The `pack` / `credential` CLI nouns, `domainpolicy.Compile` bridge, gate check loading, and complete non-Git proof remain unbuilt. [`git-lean` is the sole Git landing charter](./tillr-core-and-git-landing.md#86-owner-ruling-2026-12-17-git-lean-is-the-sole-charter); the retired `git-landing` name is historical only. Every `D-PDP` decision below remains a designer decision the owner may overturn.

> **In short.** A consumer can distribute review loops, escalation ladders, checks, watch rules, and prompt assets as a SHA-pinned **domain pack** (`pack.toml` + `packs.lock`), customize it with `[[patches.*]]`, and bind secrets by pointer. The pack mechanism complements - rather than replaces - charter bundles: `git-lean` remains the sole built-in Git charter, while a portable `chart` pack composes its own charter bundle and domain policy without forking core.

**Why it matters.** Without a pack layer, every repository or team that wants shared review loops, compliance rulebooks, escalation ladders, or a non-Git lifecycle (`chart`) has to copy-paste files across repos or fork `tillr`. The built resolver borrows Gas City Packs v2's manifest, lockfile pinning, `[[patches]]` overrides, and secret-by-pointer credentials without coupling `tillr` to `gc`'s runtime or Dolt.

**The shape.** A conventional pack directory (`pack.toml` + reserved subdirectories), deterministic locked resolution into a content-addressed cache, binding-qualified item merging, `[[patches.*]]` no-fork overrides, and pointer-only `credentials.toml`. Repo, XDG, and embedded charter bundles keep their existing discovery and byte identity; domain-policy packs reference that charter substrate rather than inventing a second copy.

**Cost.** Keep the built `tools/tillr/pack` package distinct from repository-mirror synchronization. Complete the `tillr pack {sync,lock,check,resolve}` and `tillr credential add` faces, replace `domainpolicy.Compile`'s bespoke manifest/import loader with the pack resolver, and wire read-only resolution into drain and gate. The embedded `git-lean` default policy must reuse the existing charter bundle and its workflows instead of reviving `git-landing`.

**Start at [§2](#2-domain-pack-layout-and-packslock)** for the pack layout and pinning rules, and [§5](#5-peer-packs-git-lean-bundle-vs-chart) for the `git-lean` vs. `chart` boundary.

**Needs your ruling:** None - [`OQ-PDP1`](#OQ-PDP1) is withdrawn and superseded by designer decision [`D-PDP4`](#D-PDP4) (all five designer's decisions [`D-PDP1`](#D-PDP1)–[`D-PDP5`](#D-PDP5) may be overturned by the owner); umbrella format choice [`OQ-DDP1`](./declarative-domain-policy.md#OQ-DDP1) is already settled in [`D-DDP5`](./declarative-domain-policy.md#D-DDP5).

**Reads with:** [`declarative-domain-policy.md`](./declarative-domain-policy.md) (umbrella boundary), [`gascity-borrowing.md`](../research/gascity-borrowing.md) (Gas City Packs v2 audit), [`declarative-review-loops.md`](./declarative-review-loops.md) (P1), [`declarative-escalation-ladders.md`](./declarative-escalation-ladders.md) (P2), and [`tillr-core-and-git-landing.md`](./tillr-core-and-git-landing.md) (charter split).

---

## 1. Non-Goals (No `gc` Coupling)

This design borrows Gas City Packs v2's **best architectural ideas** (well-known directories, `packs.lock` commit pinning, binding-qualified names, `[[patches.*]]`, `[defaults]`, secret-by-pointer credentials) while explicitly **refusing** bi-directional Gas City runtime coupling ([`D-DDP1`](./declarative-domain-policy.md#D-DDP1)):

- `tillr` does not run `gc` services, tmux sessions, Dolt stores, or `gc` bead formulas.
- A `tillr` pack is validated strictly against `tillr`'s own schemas (`charter/definition.json`, P1 `loops/`, P2 `escalation/`, `checks/`, `watch/`).

---

## 2. Domain Pack Layout and `packs.lock`

### 2.1 Reserved directory layout

Every domain pack is a directory containing `pack.toml` (`schema = 1` for `tillr` packs, strict TOML per [`D-DDP5`](./declarative-domain-policy.md#D-DDP5), outer envelope aligned with Gas City Packs v2 per [`D-PDP4`](#D-PDP4)) and zero or more reserved `tillr`-native subdirectories (unknown top-level machine-readable directories are refused by `tillr pack check`):

```text
<pack-root>/
├── pack.toml                 # required: [pack], [imports.<binding>], [defaults], [[patches.*]]
├── charter/
│   └── definition.json       # optional: strict tillr charter (states, transitions, completes, hooks)
├── workflows/                # P1 composable workflows (extends, [vars], condition)
├── loops/                    # P1 orchestrator-driven [check] review-fix loops
├── escalation/               # P2 ladders, domain holds, transient retry policies
├── checks/                   # mechanical gate/check declarations (*.json)
├── watch/                    # domain watch rules (*.toml)
├── template-fragments/       # shared prompt fragments (append_fragments)
└── assets/                   # private prompts (description_file = "../assets/..."), scripts, hooks
```

### 2.2 `pack.toml` and `packs.lock` pinning

Remote imports declare `[imports.<binding>]` with `source` (Git URL, optional `//subpath`, or relative local path) and exact commit pinning (`version = "sha:<40-hex>"`):

```toml
# pack.toml
[pack]
name = "my-repo-policy"
schema = 1
description = "Repo-level composition over git-lean policy and org review pack."

[imports.base]
source = "builtin://git-lean"

[imports.org_review]
source = "https://github.com/example/agent-packs.git//pr-review"
version = "sha:9f2c8b4e1a7d3c6e5b0a8f1d2e3c4b5a6d7e8f9a"
```

- **Lockfile (`packs.lock`, committed to the repo):** Records the flattened transitive closure of every imported pack: `(binding, source, subpath, resolved_sha, tree_sha256)`.
- **Zero silent network fetches ([`D-PDP3`](#D-PDP3)):** `tillr drain` and `tillr-gate` **never** run `git fetch` or float against a branch. Only explicit `tillr pack sync` / `tillr pack lock` touches the network, invoking the system `git` binary so `yolo-git` broker permissions apply transparently.
- **Cache location:** Extracted content-addressed pack trees live under `$XDG_CACHE_HOME/tillr/packs/` on a host or the jail's configured durable cache root (never `/tmp`).
- **Diamond conflict rule:** Two transitive imports naming the same `(source, subpath)` at different commit SHAs fail loudly at resolution time - never silently picking one.

---

## 3. Binding Namespaces, `[defaults]`, and No-Fork `[[patches.*]]`

Borrowed from Gas City's binding-qualified namespacing and `[[patches.agent]]`:

1. **Qualified identity (`<binding>.<name>`):** Every imported workflow, loop, escalation hold, check, and prompt fragment is addressed by its consumer-chosen binding (`org_review.security-check`). Two packs defining `reviewer` never collide.
2. **Pack `[defaults]`:** Fills unset fields on discovered items in the pack (e.g., default `check_timeout = "5m"`, default `append_fragments = ["repo-conventions"]`) without repeating them on every file.
3. **No-fork `[[patches.*]]` overrides:** Consumers customize an imported pack without copying or forking it:
   - `[[patches.loop]]` - override `seat`, `check_timeout`, `infra_retry_max`, `description_file`, or `vars` on a target `<binding>.<loop-id>`.
   - `[[patches.escalation]]` - override `on_timeout`, `timeout`, or append/reorder optional rungs on a target `<binding>.<ladder-id>`.
   - `[[patches.check]]` - disable an optional check (`enabled = false`) or adjust timeout; `--strict` attestation mode forbids user-local overrides from disabling required org checks.
   - Targeting a nonexistent `<binding>.<id>` is a hard validation error (catches silent drift when bumping a pack SHA).
4. **Precedence (lowest to highest):** Transitive imports (lexicographical binding order) -> direct `[imports]` -> repo-local files and `[[patches.*]]` -> user-local seat policy (seat-to-model mapping only; packs never hijack local API keys or quota shares, [`D-PDP1`](#D-PDP1)).

### 3.1 Gate check loading, merge, namespace, and timeout overrides (`D-PDP5`)

Designer's decision ([`D-PDP5`](#D-PDP5); owner may overturn): `tillr-gate` consumes pack checks and `[[patches.check]]` overrides strictly read-only through `domainpolicy.Compile` under the following contract:

1. **Read-only entry point and `packs.lock` path:**
   - `tillr-gate` calls `domainpolicy.Compile(worktree, ...)` (`tools/tillr/domainpolicy/compile.go`) rather than invoking `pack.Resolve` directly or running `git` / writing the pack cache ([`D-PDP3`](#D-PDP3)). `domainpolicy.Compile` wires `pack.Resolve` read-only against `<worktree>/pack.toml`, `<worktree>/packs.lock`, and the local content-addressed cache (`$XDG_CACHE_HOME/tillr/packs/<tree_sha256>` or configured durable cache root), exposing the resolved, patched `KindCheck` items on `EffectivePolicy` (`EffectivePolicy.Checks()` / `Snapshot.Checks`).
   - `<worktree>` is the candidate checkout being judged: `--worktree` in `checksFace` (`tools/tillr-gate/checks.go`, which `change-gate` also invokes with `--worktree .`) and `--root` (defaulting to `os.Getwd()`) in directory-mode `planFace` (`tools/tillr-gate/main.go`).
   - When `tillr-gate plan --registry <file.json>` receives a pre-generated registry file rather than a directory, `LoadRegistry` (`tools/tillr-gate/registry.go`) verifies and loads that sealed file as-is without calling `domainpolicy.Compile` or merging pack checks.
   - When `<worktree>/pack.toml` and `<worktree>/packs.lock` are absent, `domainpolicy.Compile(worktree)` falls back cleanly to the embedded `builtin://git-lean` default policy and contributes zero extra pack checks, leaving zero-config repositories unchanged. The charter itself continues to resolve through the existing embedded charter bundle, preserving one source of truth. When `<worktree>/pack.toml` or `<worktree>/packs.lock` is present and fails verification (invalid TOML, unknown key, missing/mismatched `packs.lock` entry, uncached or tampered `tree_sha256`, diamond SHA conflict, dangling `[[patches.*]]`, or literal secret), `tillr-gate` refuses ("could not judge") with no partial fallback and no network fetch.
   - When `domainpolicy.Compile` resolves a repository checkout root containing `pack.toml`, non-pack repository directories (such as `tools/`, `docs/`, or `src/`) coexist beside `pack.toml` and reserved pack subdirectories, while every imported pack still enforces strict reserved-directory validation (`ValidatePackDir` / `ValidatePackFS` in `tools/tillr/pack/validate.go`).
2. **Merge rule between pack `checks/*.json` and `[gate] checks_dir` (`tools/gate/checks/*.json`):**
   - In directory mode, `tillr-gate` loads direct `*.json` declarations from `--checks` (or `[gate] checks_dir` in `.tillr.toml`, default `tools/gate/checks`) and merges the resolved `KindCheck` items from `EffectivePolicy.Checks()` in deterministic sorted `Qualified` order.
   - An explicitly passed `--checks` directory must exist. When `--checks` is omitted and the default `[gate] checks_dir` does not exist on disk, `tillr-gate` tolerates its absence if the resolved pack closure supplies at least one check declaration; if both sources together yield zero declarations (before `enabled = false` filtering), `tillr-gate` fails with its standard no-declarations error.
   - Every pack check file `<pack>/checks/<name>.json` must conform to `tillr-gate`'s strict `checkFile` JSON schema (`parseCheckDeclaration` with `DisallowUnknownFields()` in `tools/tillr-gate/checkfiles.go`) after the pack bridge consumes the three pack-layer metadata/override keys (`required`, `enabled`, `timeout`). Within a pack, the JSON `"id"` field must equal the filename stem `<name>` (mismatches are refused loudly). All pack checks are schema-validated before `enabled = false` filtering so malformed declarations are never hidden.
   - **Effective gate check ID:** Repo `[gate] checks_dir` checks and repo-local root pack checks (`<worktree>/checks/<name>.json`, `Binding == ""`) keep their bare `"id"`. Imported pack checks (`Binding != ""`) take their binding-qualified `Item.Qualified` (`<binding>.<id>`, e.g. `org_review.security` or transitive `org.sub.security`) as both `Declaration.ID` and `Declaration.Kind`, so identically named checks from distinct imported packs never collide.
   - **Duplicate-ID refusal:** If any two declarations across `[gate] checks_dir` and the resolved pack closure share an effective `Declaration.ID`, `tillr-gate` refuses with a hard duplicate-ID error naming both sources and emits no plan or verdict (no silent shadowing; consistent with [Gate reference](../reference/gate.md#a-check-is-one-declaration-file)).
   - **`enabled = false` exclusion:** A pack check whose effective `enabled` is `false` after `[[patches.check]]` application (subject to `--strict` attestation refusal for `"required": true` checks under user-local overrides) is excluded from `Registry.Declarations` before planning/selection (distinct from `[gate] disabled_tests`, which quarantines broken checks as `ResultDisabled`).
   - **Deterministic digest binding:** Each enabled pack check's `DeclarationDigest` is the SHA-256 of its canonicalized effective (post-patch) JSON declaration bytes, and `Registry.Digest` hashes the repo `checks_dir` declarations plus the sorted enabled pack declarations independent of absolute disk or cache paths. Changing a `[[patches.check]]` `enabled` or `timeout` override therefore moves `Registry.Digest` and `PlanCheck.DeclarationDigest`, invalidating stale plans and `treeFingerprint` cache entries (`tools/tillr-gate/memory.go`).
3. **`[[patches.check]]` target namespace:**
   - `[[patches.check]]` targets strictly the resolved pack closure's `KindCheck` namespace (`Item.Qualified` in `tools/tillr/pack/patch.go`): `<binding>.<id>` for imported pack checks (relative to the declaring pack's binding scope) and bare `<id>` for root-pack `<worktree>/checks/<id>.json`.
   - Because imported pack checks enter `tillr-gate` with `Declaration.ID = <binding>.<id>` and root-pack checks enter with `Declaration.ID = <id>`, the `[[patches.check]]` target name and the `tillr-gate` check ID are identical for every pack check.
   - Checks declared solely in `[gate] checks_dir` (`tools/gate/checks/*.json`) are repository-owned files edited directly rather than targeted by `[[patches.check]]`; naming a `checks_dir`-only check ID in `[[patches.check]]` fails dangling-target validation in `pack.Resolve`.
4. **Timeout overrides on gate checks:**
   - `[[patches.check]]` `timeout` overrides apply to `tillr-gate` checks under `tillr-gate`'s tier contract (`checkFile.validate` in `tools/tillr-gate/checkfiles.go`, `watchCommand` enforcement in `tools/tillr-gate/run.go`). A positive Go duration string (`"2m"`, `"90s"`) converts to integer milliseconds `int(d / time.Millisecond)`; sub-millisecond durations (`< 1ms`) are rejected so `timeout_ms` never truncates to `0`.
   - **`tier: "heavy"` and `tier: "live"` checks:** An explicit `[[patches.check]]` `timeout` overrides `Declaration.TimeoutMS` (enforced as the hard wall-clock deadline). A pack's `[defaults].check_timeout` supplies `timeout_ms` only when the check declaration omits `timeout_ms`; it never overwrites an explicitly declared `timeout_ms`.
   - **`tier: "fast"` checks:** Because `checkFile.validate()` forbids `timeout_ms` on `tier: "fast"` checks (which use `budget_ms` as a soft target), a pack-wide `[defaults].check_timeout` may coexist with `tier: "fast"` checks but leaves them unchanged. The gate-consumer task must update `applyDefaults` in `tools/tillr/pack/items.go` to skip `"timeout"` when `tier == "fast"` or `timeout_ms` is already present. An explicit `[[patches.check]]` setting `timeout` on a `tier: "fast"` gate check is different observable input and must be refused with an actionable validation error; it is never truncated to `timeout_ms = 0` or silently hidden. Focused tests must distinguish the accepted default/skipped case from the refused explicit-patch case.

---

## 4. Secret-by-Pointer `credentials.toml` and Env Scrubbing

Borrowed from Gas City's `internal/gitcred` (`cmd_import_credential.go`), `internal/credentialprovider`, and `trust-boundaries.md` ([`D-PDP2`](#D-PDP2)):

- **Zero literal secrets in tracked config:** Pack manifests, workflows, and `credentials.toml` **never** hold raw tokens or passwords. `credentials.toml` (stored host/repo-local with mode `0600` or env-referenced) binds a named credential slot to a **pointer**:
  - `source = "env:<VAR_NAME>"` (validated against `^[A-Z_][A-Z0-9_]*$`),
  - `source = "file:<PATH>"` (must be `0600`, read at exec time), or
  - `source = "helper"` with `argv = ["..."]` (non-interactive JSON credential provider with secret-safe error codes and a `10s` timeout).
- **Literal-secret refusal:** `tillr pack check`, `tillr pack resolve`, and `tillr credential add` actively reject values matching secret prefixes (`ghp_`, `github_pat_`, `sk-`, `AKIA`, `xoxb-`, PEM headers) in pack files or `credentials.toml` with a clear error directing the user to a pointer.
- **Pointer validation stays read-only:** `pack check`, `pack resolve`, and `credential add` validate credential-file mode, TOML shape, slot names, pointer types, helper argv/timeout syntax, and literal-secret absence through `cred.Load` / `cred.ValidateSlot`, but do not dereference `env:`, `file:`, or `helper` pointers. Consequently these commands never require a secret to be available, invoke a helper, or place a secret value in stdout; only an execution path that actually launches a hook resolves declared slots.
- **Ambient secret stripping:** Orchestrator-invoked pack commands and hooks strip inherited environment variables whose names contain `TOKEN`, `SECRET`, `PASSWORD`, `PRIVATE_KEY`, `API_KEY`, `ACCESS_KEY`, or `CREDENTIAL`, injecting *only* credentials explicitly declared in the pack's `requires_credentials = ["<slot>"]` and bound in `credentials.toml`. Failure logs redact resolved secret values before writing events.

---

## 5. Peer Packs: `git-lean` Bundle vs. `chart`

The pack layer and charter bundles solve adjacent problems. A **charter bundle** supplies the active lifecycle, brief template, workflows, commands, and completion hook through repo / `TILLR_CHARTER_PATH` / XDG / built-in discovery. A **domain pack** supplies portable policy imports, lockfiles, patches, loops, escalation, checks, watch rules, assets, and credentials. A standalone pack may carry `charter/definition.json`; a host that already has a discovered bundle must bind to that bundle's effective definition, not maintain a duplicate byte copy. The embedded `git-lean` path therefore reuses [`tools/tillr/definition/builtin/git-lean/`](../../tools/tillr/definition/builtin/git-lean/) and contributes domain policy through the built-in `git-lean` pack. `git-landing` is retired and must not return as a compatibility pack.

| Dimension | embedded `git-lean` (default Git bundle + policy pack) | `chart` domain pack (non-Git consumer) |
| :--- | :--- | :--- |
| **Charter / bundle** | Existing `git-lean` lifecycle, `in-queue -> landed`, `completes: "landing"`, bundled brief and workflows | Discovered `chart` bundle: `queued -> reviewed -> published`, `completes: "hook"`, `hooks.argv: ["chart-hook"]` |
| **Loops (`loops/`)** | Git-domain post-gate policy as it migrates out of live hardcoded review paths | `artifact-review.toml` (schema validator + domain reviewer loop) |
| **Escalation (`escalation/`)** | Git domain holds and their current statemap/handler bindings | `worker -> reviewer -> owner`; domain holds (`upstream-api-down`, `schema-check-stalled`) |
| **Checks & Watch (`checks/`, `watch/`)** | Repository / pack checks and drain watch rules | `chart` artifact checks + `chart` SLA watch rules |
| **Credentials (`credentials.toml`)** | Optional broker or remote-pack credential pointer | `chart_api` pointer (`env:CHART_API_TOKEN` or `helper`) injected only into `chart-hook` |

---

## 6. Completeness and Operational Invariants

- **Degenerate inputs:** No `pack.toml` in a repo resolves cleanly to the embedded `builtin://git-lean` policy. Unknown keys in `pack.toml` or `packs.lock`, dangling `[[patches.*]]` targets, diamond SHA conflicts, or literal secrets (including in `credentials.toml`) fail `tillr pack check` and `tillr pack resolve` with exit 2.
- **Defaults (with units):** `helper_timeout = "10s"`, cache dir `$XDG_CACHE_HOME/tillr/packs` (or the jail's configured durable cache root), lockfile path `packs.lock` beside `pack.toml`.
- **Trigger:** Network fetch runs **only** on explicit `tillr pack sync` / `tillr pack lock`; local read-only verification (`tillr pack check` / `domainpolicy.Compile`) runs on `tillr drain loop --check`, drain startup, pass-boundary reload, and directory-mode `tillr-gate` (`checks` and `plan --registry <dir>`).
- **Concurrency & ordering:** Import bindings resolve in deterministic lexicographical order; pack cache extraction writes to a temp directory and atomically renames into `<cache>/<tree_sha256>` so concurrent readers never observe partial trees.
- **One writer:** Only `tillr pack lock` / `sync` writes `packs.lock` and the pack cache; `tillr-drain` and `tillr-gate` are strictly read-only consumers of resolved packs.
- **Existing state:** Existing repositories without `pack.toml` require zero changes and automatically load the embedded `git-lean` policy alongside the existing charter-bundle fallback.
- **Forbidden behavior:** Core must never branch on pack name (`git-lean` vs. `chart`); remote imports must never float without a lockfile SHA during drain; packs must never override local model/quota seat policies, duplicate the active charter's definition, or read undeclared ambient secrets.
- **What done looks like:** `tillr pack resolve --json` prints the deterministic resolved pack closure, tree digests, and patched policy; drain and directory-mode gate consume that same graph read-only; and an end-to-end test runs a `chart` charter bundle plus domain pack in a directory with no `.git` folder through queue -> P1 check loop -> P2 escalation -> hook completion.

---

## 7. Open Questions

None - [`OQ-PDP1`](#OQ-PDP1) is withdrawn under [Operating rulings Section 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) and superseded by designer decision [`D-PDP4`](#D-PDP4) in the [Decision Ledger](#decision-ledger) below (the owner may overturn it).

---

## Decision Ledger

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-PDP1"></a>`D-PDP1` | **Designer's decision (owner may overturn):** Local seat policy remains authoritative for backends, models, fallback chains, and quota shares; imported packs name capability seats only. | 2026-12-06 | [§3](#3-binding-namespaces-defaults-and-no-fork-patches) | ✅ pack merge and validation |
| <a id="D-PDP2"></a>`D-PDP2` | **Designer's decision (owner may overturn):** Enforce secret-by-pointer `credentials.toml` with literal-token refusal and ambient secret-env stripping for all pack commands and hooks. | 2026-12-06 | [§4](#4-secret-by-pointer-credentialstoml-and-env-scrubbing) | partial: loader/scrubber/redactor built; command and hook wiring remains |
| <a id="D-PDP3"></a>`D-PDP3` | **Designer's decision (owner may overturn):** Forbid silent network fetches during drain/gate runs; resolve remote packs strictly from `packs.lock` and the local content-addressed cache via system `git`. | 2026-12-06 | [§2.2](#22-packtoml-and-packslock-pinning) | ✅ resolver/`Sync`/`Lock`; consumers remain to wire |
| <a id="D-PDP4"></a><a id="OQ-PDP1"></a>`D-PDP4` ([`OQ-PDP1`](#OQ-PDP1)) | **Designer's decision (owner may overturn); [`OQ-PDP1`](#OQ-PDP1) withdrawn / superseded:** Keep the outer pack envelope aligned with Gas City Packs v2 conventions (`pack.toml` with `[pack]`, `[imports.<binding>]`, `[defaults]`, `[[patches.*]]`, plus `packs.lock`) while keeping all internal directories and schemas `tillr`-native, decoded in strict TOML per [`D-DDP5`](./declarative-domain-policy.md#D-DDP5), with zero `gc` runtime coupling ([`D-DDP1`](./declarative-domain-policy.md#D-DDP1)). The active charter continues to resolve through the charter-bundle substrate; a pack must not duplicate it. **Rejected:** Purely custom outer filenames or a second embedded charter copy. | 2026-12-06, reconciled 2026-12-22 | [§2.1](#21-reserved-directory-layout), [§5](#5-peer-packs-git-lean-bundle-vs-chart) | ✅ envelope in `tools/tillr/pack`; bundle binding remains |
| <a id="D-PDP5"></a>`D-PDP5` | **Designer's decision (owner may overturn):** `tillr-gate` consumes pack checks strictly read-only via `domainpolicy.Compile(worktree)` (`<worktree>/packs.lock`) in directory mode (`checks` and `plan --registry <dir>`, leaving pre-generated registry files sealed). Imported pack checks merge with `[gate] checks_dir` under binding-qualified ID `<binding>.<id>` (bare `<id>` for root-pack `checks/<id>.json`), duplicate effective IDs are a hard error, `[[patches.check]]` targets strictly pack-closure `KindCheck` IDs (`enabled = false` excludes after schema validation; `timeout` overrides `TimeoutMS` on `heavy`/`live` checks and is refused on `fast` checks, while `[defaults].check_timeout` skips `fast` checks and explicit `timeout_ms`), and `DeclarationDigest`/`Registry.Digest` bind canonical post-patch declarations. | 2026-12-16 | [§3.1](#31-gate-check-loading-merge-namespace-and-timeout-overrides-d-pdp5), [§6](#6-completeness-and-operational-invariants) | not built |
