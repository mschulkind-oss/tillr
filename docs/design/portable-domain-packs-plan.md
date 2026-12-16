---
title: "Portable domain packs — implementation plan"
author: "Agent"
date: 2026-12-08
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
summary: "Surveyed at commit 1124b867c124 (2026-12-08): tools/tillr/domainpolicy and tools/tillr/workflow are present on HEAD while tools/tillr/pack and the pack/credential CLI nouns do not exist yet; zero open questions remain, and six sequential tasks (pdp-1 through pdp-6) deliver the pack resolver and lockfile cache, binding namespaces and [[patches.*]] overrides, secret-by-pointer credentials.toml and env scrubbing, CLI and drain/gate read-only wiring, full builtin://git-landing extraction, and non-Git chart end-to-end verification."
vantage:
  status-chip: true
---

# Portable domain packs — implementation plan

**Design:** [`portable-domain-packs.md`](./portable-domain-packs.md)
**Tree surveyed at:** `1124b867c124` (2026-12-08)

All five designer decisions ([`D-PDP1`](./portable-domain-packs.md#D-PDP1)–[`D-PDP5`](./portable-domain-packs.md#D-PDP5), superseding [`OQ-PDP1`](./portable-domain-packs.md#OQ-PDP1)) and umbrella format decision [`D-DDP5`](./declarative-domain-policy.md#D-DDP5) are settled and open to owner overturn. Zero open questions block build. Reviewing the 2026-12-06 update to [`declarative-review-loops.md`](./declarative-review-loops.md) (`69f21ce0cbce`, settling [`OQ-DRL1`](./declarative-review-loops.md#OQ-DRL1) and adding [`D-DRL4`](./declarative-review-loops.md#D-DRL4)–[`D-DRL6`](./declarative-review-loops.md#D-DRL6)) confirms [`portable-domain-packs.md`](./portable-domain-packs.md) requires no adjustment: `[[patches.loop]]` exposes no worker round-count ceiling, and its `workflows/`, `loops/`, `template-fragments/`, and `assets/` directories align directly with `tools/tillr/workflow`.

## Ground truth on HEAD

- **Umbrella policy and workflow compiler substrates exist on `1124b867c124`:** [`tools/tillr/domainpolicy/`](../../tools/tillr/domainpolicy/) (`Compile`, `EffectivePolicy`, `PackManifest`, `PackLock`, `builtin/default/`), [`tools/tillr-drain/internal/domainpolicy/`](../../tools/tillr-drain/internal/domainpolicy/) (`Holder` pass-boundary snapshot swap), [`tools/tillr-cli/policy.go`](../../tools/tillr-cli/policy.go) (`tillr policy check --json`), and [`tools/tillr/workflow/`](../../tools/tillr/workflow/) (`compile.go`, `ir.go`, `json.go`, `toml.go`) are present on HEAD.
- **Strict TOML dependency already present:** [`tools/tillr/go.mod`](../../tools/tillr/go.mod) already requires `github.com/pelletier/go-toml/v2 v2.2.3`, so `tools/tillr/pack` adds zero new external Go dependencies.
- **No `tools/tillr/pack` package or `pack`/`credential` CLI nouns exist yet:** `ls tools/tillr/pack` fails with `No such file or directory` on `1124b867c124`, and `nouns` in [`tools/tillr-cli/main.go`](../../tools/tillr-cli/main.go) does not yet include `pack` or `credential`.
- **Current `domainpolicy.Compile` handles only `builtin://` and repo-local `loops/`/`escalation/`:** [`tools/tillr/domainpolicy/compile.go`](../../tools/tillr/domainpolicy/compile.go) does not yet perform transitive local/remote pack resolution, `packs.lock` `tree_sha256` verification, diamond SHA conflict checks, reserved top-level directory enforcement, `[defaults]` merging, `[[patches.*]]` override application, or `credentials.toml` pointer resolution.
- **Git-landing assets remain spread outside the built-in pack:** [`tools/tillr/definition/landing.json`](../../tools/tillr/definition/landing.json), [`config/tillr/workflows/`](../../config/tillr/workflows/), [`tools/gate/checks/`](../../tools/gate/checks/), and [`tools/tillr-watch/rules/`](../../tools/tillr-watch/rules/) are not yet bundled inside `builtin://git-landing`; [`tools/tillr/domainpolicy/builtin/default/`](../../tools/tillr/domainpolicy/builtin/default/) currently contains only `pack.toml`, `loops/post-gate-review.toml`, and `escalation/default.toml`.
- **Existing packages to keep distinct:** [`tools/tillr/packsync/`](../../tools/tillr/packsync/), [`tools/tillr/packmirror/`](../../tools/tillr/packmirror/), and [`tools/tillr/packdocs/`](../../tools/tillr/packdocs/) own repository mirror synchronization and documentation packaging; domain pack loading lives in a new `tools/tillr/pack` package.

## Map and traps

- **Package boundary (`tools/tillr/pack` vs. repository-mirror packages):** Keep `tools/tillr/pack` strictly separate from `tools/tillr/packsync`, `tools/tillr/packmirror`, and `tools/tillr/packdocs`. Keep all internal pack schemas `tillr`-native with zero Gas City runtime coupling ([`D-DDP1`](./declarative-domain-policy.md#D-DDP1), [`D-PDP4`](./portable-domain-packs.md#D-PDP4)).
- **Zero silent network fetches ([`D-PDP3`](./portable-domain-packs.md#D-PDP3)):** Only explicit `tillr pack sync` and `tillr pack lock` may touch the network (invoking system `git` so `yolo-git` broker permissions apply transparently) and write `packs.lock` or the pack cache. `tillr-drain`, `tillr-gate`, and `tillr pack check`/`resolve` must be strictly read-only consumers of `packs.lock` and the local cache.
- **Cache safety and atomicity:** Store extracted content-addressed pack trees under `$XDG_CACHE_HOME/tillr/packs/<tree_sha256>` (or the jail's configured durable cache root, never `/tmp`), writing to a sibling temp directory and atomically renaming so concurrent readers never observe partial trees.
- **Seat-policy sovereignty ([`D-PDP1`](./portable-domain-packs.md#D-PDP1)):** Imported packs may name capability seats only; local seat policy remains authoritative for backends, models, fallback chains, and quota shares.
- **Secret hygiene ([`D-PDP2`](./portable-domain-packs.md#D-PDP2)):** Reject literal secret prefixes (`ghp_`, `github_pat_`, `sk-`, `AKIA`, `xoxb-`, PEM headers) in `pack.toml`, `credentials.toml`, and `tillr credential add`; enforce mode `0600` on `credentials.toml` and `file:` targets; bound `helper` providers to `10s`; strip ambient secret env vars (`TOKEN`, `SECRET`, `PASSWORD`, `PRIVATE_KEY`, `API_KEY`, `ACCESS_KEY`, `CREDENTIAL`) before exec and redact resolved secret values from logs and events.
- **Drain architecture rules (`TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)):** Add no new non-test `.go` files to `tools/tillr-drain/drain/`; place new drain-side wiring under `tools/tillr-drain/internal/` with a valid `// tillr-arch: layer=<N> imports=<csv>` header in `doc.go`, and keep `struct Loop` within `maxLoopFields` and `maxLoopMutexes`. Run `go -C tools/tillr-drain test . -run '^TestArchitecture$'` on every drain commit.
- **Formatting and pack mirror sync:** Every commit touching `tools/tillr*` must run `just format` (after `git add`) and `just pack-sync`, committing `yolo-packs/tillr/` mirror updates in the same commit.

## Tasks

### Task pdp-1: Build `tools/tillr/pack` manifest, reserved-directory validator, lockfile verifier, and content-addressed cache

Create `tools/tillr/pack` implementing strict TOML (`github.com/pelletier/go-toml/v2` with `DisallowUnknownFields()`) decoding for `pack.toml` (`schema = 1`) and `packs.lock`, reserved top-level directory enforcement, deterministic transitive import resolution, diamond SHA conflict detection, `tree_sha256` verification, and atomic content-addressed cache management ([§2](./portable-domain-packs.md#2-domain-pack-layout-and-packslock), [§6](./portable-domain-packs.md#6-completeness-and-operational-invariants), [`D-PDP3`](./portable-domain-packs.md#D-PDP3), [`D-PDP4`](./portable-domain-packs.md#D-PDP4)). Keep `tools/tillr/packsync`, `tools/tillr/packmirror`, and `tools/tillr/packdocs` untouched. Run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Creates:** `tools/tillr/pack/`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test -timeout 60s ./pack/...`
- **Criteria:**
  - **c1:** Strict TOML decoding of `pack.toml` (`[pack]`, `[imports.<binding>]`, `[defaults]`, `[[patches.*]]`, `requires_credentials`) and `packs.lock` (`(binding, source, subpath, resolved_sha, tree_sha256)`) rejects unknown keys and malformed `version` values (requiring `sha:<40-hex>` for remote Git imports), and directory validation permits only the reserved top-level pack directories (`charter`, `workflows`, `loops`, `escalation`, `checks`, `watch`, `template-fragments`, `assets`), failing unknown machine-readable top-level directories with deterministic diagnostics.
  - **c2:** Transitive import resolution walks bindings in deterministic lexicographical order across `builtin://`, relative local paths, and locked remote packs, computes and verifies `tree_sha256` against `packs.lock`, and fails loudly when two transitive imports name the same `(source, subpath)` at different commit SHAs.
  - **c3:** Explicit `Sync`/`Lock` invokes system `git` (never called by `Resolve` or `Check`) to materialize pinned remote commits into `$XDG_CACHE_HOME/tillr/packs/<tree_sha256>` (or an injected durable cache root, never `/tmp`) via temp-dir extraction and atomic rename, covered by unit tests using local bare Git repos with zero external network access.

### Task pdp-2: Implement binding namespaces, `[defaults]` merging, and no-fork `[[patches.*]]` overrides in `tools/tillr/pack`

Add binding-qualified namespacing (`<binding>.<name>`), `[defaults]` field filling, and no-fork `[[patches.loop]]`, `[[patches.escalation]]`, and `[[patches.check]]` override merging to `tools/tillr/pack`, enforcing deterministic precedence, dangling-target refusal, `--strict` check attestation, and local seat-policy sovereignty ([§3](./portable-domain-packs.md#3-binding-namespaces-defaults-and-no-fork-patches), [§6](./portable-domain-packs.md#6-completeness-and-operational-invariants), [`D-PDP1`](./portable-domain-packs.md#D-PDP1)). Run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** pdp-1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test -timeout 60s ./pack/... -run '^TestNamespace|^TestDefaults|^TestPatch|^TestPrecedence'`
- **Criteria:**
  - **c1:** Imported workflows, loops, escalation holds/ladders, checks, and prompt fragments resolve under `<binding>.<name>` so two imported packs defining identically named items never collide, and `[defaults]` fills unset fields (such as `check_timeout` and `append_fragments`) without overwriting explicitly declared item fields.
  - **c2:** `[[patches.loop]]` (`seat`, `check_timeout`, `infra_retry_max`, `description_file`, `vars`), `[[patches.escalation]]` (`on_timeout`, `timeout`, optional rungs), and `[[patches.check]]` (`enabled`, `timeout`) apply in precedence order (transitive imports in lexicographical binding order -> direct `[imports]` -> repo-local files and `[[patches.*]]` -> user-local seat policy) and fail validation on any target `<binding>.<id>` that does not exist.
  - **c3:** `--strict` attestation mode refuses user-local `[[patches.check]]` overrides that disable required organization checks (`enabled = false`), and validation rejects any pack field attempting to override local backend, model, fallback-chain, or quota-share seat policy ([`D-PDP1`](./portable-domain-packs.md#D-PDP1)).

### Task pdp-3: Implement secret-by-pointer `credentials.toml` loader, literal-secret refusal, ambient env scrubbing, and log redaction

Create `tools/tillr/pack/cred` (or equivalent subpackage under `tools/tillr/pack`) implementing the `credentials.toml` pointer loader, literal-secret refusal across manifests and credential configs, ambient secret-env stripping with explicit `requires_credentials` injection, and secret redaction for failure logs and events ([§4](./portable-domain-packs.md#4-secret-by-pointer-credentialstoml-and-env-scrubbing), [§6](./portable-domain-packs.md#6-completeness-and-operational-invariants), [`D-PDP2`](./portable-domain-packs.md#D-PDP2)). Run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** pdp-2
- **Creates:** `tools/tillr/pack/cred/`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test -timeout 60s ./pack/... -run '^TestCred|^TestEnvScrub|^TestRedact'`
- **Criteria:**
  - **c1:** `credentials.toml` loader enforces mode `0600` (when file-backed) and resolves all three pointer types: `source = "env:<VAR_NAME>"` (validated against `^[A-Z_][A-Z0-9_]*$`), `source = "file:<PATH>"` (requiring mode `0600`, read at exec time), and `source = "helper"` with `argv = [...]` (non-interactive JSON output, secret-safe error codes, default `helper_timeout = "10s"`).
  - **c2:** Literal-secret scanner rejects values matching `ghp_`, `github_pat_`, `sk-`, `AKIA`, `xoxb-`, or PEM private-key headers in `credentials.toml`, `pack.toml`, and `AddPointer` inputs with an actionable error directing the caller to a pointer.
  - **c3:** Process environment builder strips inherited environment variables whose names contain `TOKEN`, `SECRET`, `PASSWORD`, `PRIVATE_KEY`, `API_KEY`, `ACCESS_KEY`, or `CREDENTIAL`, injects only slots listed in `requires_credentials = ["<slot>"]` and bound in `credentials.toml`, and redacts resolved secret values from captured stderr/failure logs before event emission, verified by unit tests including helper timeout and permission-mode failures.

### Task pdp-4: Wire `tillr pack {sync,lock,check,resolve}`, `tillr credential add`, and read-only `domainpolicy`/drain/gate consumers

Add the `pack` (`sync`, `lock`, `check [--strict]`, `resolve --json`) and `credential` (`add`) built-in nouns to [`tools/tillr-cli/main.go`](../../tools/tillr-cli/main.go), wire `tools/tillr/pack` resolution and validation into [`tools/tillr/domainpolicy/compile.go`](../../tools/tillr/domainpolicy/compile.go), and connect read-only pack verification into `tillr-drain loop --check` / startup / pass-boundary reload and directory-mode `tillr-gate` (`checks` and `plan --registry <dir>`) ([§2.2](./portable-domain-packs.md#22-packtoml-and-packslock-pinning), [§3.1](./portable-domain-packs.md#31-gate-check-loading-merge-namespace-and-timeout-overrides-d-pdp5), [§4](./portable-domain-packs.md#4-secret-by-pointer-credentialstoml-and-env-scrubbing), [§6](./portable-domain-packs.md#6-completeness-and-operational-invariants), [`D-PDP2`](./portable-domain-packs.md#D-PDP2), [`D-PDP3`](./portable-domain-packs.md#D-PDP3), [`D-PDP5`](./portable-domain-packs.md#D-PDP5)). Obey `TestArchitecture` in `tools/tillr-drain/architecture_test.go`, run `just format`, and run `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** pdp-3
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-cli test -timeout 60s . -run '^TestPack|^TestCredential' && go -C tools/tillr test -timeout 60s ./domainpolicy/... ./pack/... && go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$' && go -C tools/tillr-drain test -timeout 60s ./internal/domainpolicy/... && go -C tools/tillr-gate test -timeout 60s . -run '^TestPack'`
- **Criteria:**
  - **c1:** `tillr pack sync`, `tillr pack lock`, `tillr pack check [--strict]`, and `tillr pack resolve --json` work end-to-end via [`tools/tillr-cli/main.go`](../../tools/tillr-cli/main.go): `resolve --json` prints the deterministic resolved pack closure, tree digests, and patched policy; invalid manifests, unknown keys, dangling patches, diamond conflicts, missing cache entries, or literal secrets exit `2`.
  - **c2:** `tillr credential add` writes pointer entries to `credentials.toml` with mode `0600` and refuses literal secrets with exit `2`.
  - **c3:** `Compile` in [`tools/tillr/domainpolicy/compile.go`](../../tools/tillr/domainpolicy/compile.go), `tillr-drain loop --check` / startup / pass-boundary reload, and directory-mode `tillr-gate` (`checks` and `plan --registry <dir>`, leaving pre-generated registry files sealed) consume resolved packs strictly read-only via `domainpolicy.Compile(worktree)` (`<worktree>/packs.lock`, zero `git fetch` or cache writes) per [§3.1](./portable-domain-packs.md#31-gate-check-loading-merge-namespace-and-timeout-overrides-d-pdp5) and [`D-PDP5`](./portable-domain-packs.md#D-PDP5): imported pack checks merge with `[gate] checks_dir` under `<binding>.<id>` (bare `<id>` for root-pack `checks/<id>.json`), duplicate effective IDs fail loudly, `[[patches.check]]` targets pack-closure `KindCheck` IDs (`enabled = false` excludes after schema validation; `timeout` overrides `TimeoutMS` on `heavy`/`live` checks and refuses explicit `timeout` patches on `fast` checks while `[defaults].check_timeout` skips `fast` checks and explicit `timeout_ms`), canonical post-patch bytes bind `DeclarationDigest` and `Registry.Digest`, `TestArchitecture` passes with no new domain `.go` files in `tools/tillr-drain/drain/`, and zero-config repositories still fall back cleanly to `builtin://git-landing`.

### Task pdp-5: Complete `builtin://git-landing` embedded domain pack extraction and core boundary guards

Bundle the embedded `git-landing` charter ([`tools/tillr/definition/landing.json`](../../tools/tillr/definition/landing.json) -> `<pack-root>/charter/definition.json`), workflows, P1 review loops, P2 escalation tables, checks, watch rules, and prompt assets into one built-in `builtin://git-landing` pack directory compiled into the binary, and add static core-vs.-domain boundary tests ([§5](./portable-domain-packs.md#5-peer-packs-git-landing-extracted-vs-chart), [§6](./portable-domain-packs.md#6-completeness-and-operational-invariants)). Run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** pdp-4
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test -timeout 60s ./pack/... ./definition/... ./domainpolicy/... && go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$'`
- **Criteria:**
  - **c1:** `builtin://git-landing` embeds its `pack.toml`, charter `definition.json`, and reserved subdirectories (`charter`, `workflows`, `loops`, `escalation`, `checks`, `watch`, `template-fragments`, `assets`) inside one built-in pack tree validated by `tillr pack check` and resolved cleanly by `tillr pack resolve --json` for zero-config repositories.
  - **c2:** Existing `tools/tillr/definition` tests and zero-config `tillr-drain` repository fixtures load the embedded `git-landing` charter and policy with zero behavioral regressions and zero required repository migration.
  - **c3:** Static AST/source guard tests fail if `tools/tillr/pack`, `tools/tillr/domainpolicy`, or drain pack-consumer packages branch on pack name (`"git-landing"` vs. `"chart"`), invoke network `git fetch` outside `Sync`/`Lock`, or bypass ambient secret scrubbing on pack hook execution.

### Task pdp-6: Add non-Git `chart` end-to-end domain pack fixture test and settle design docs to `BUILT`

Add an end-to-end integration test executing a complete non-Git `chart` domain pack in a directory containing no `.git` folder through queue -> P1 check loop -> P2 escalation -> `chart-hook` completion with secret-by-pointer `credentials.toml` injection, and settle [`portable-domain-packs.md`](./portable-domain-packs.md) and `portable-domain-packs-plan.md` to `stage: BUILT` ([§5](./portable-domain-packs.md#5-peer-packs-git-landing-extracted-vs-chart), [§6](./portable-domain-packs.md#6-completeness-and-operational-invariants)). Run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** pdp-5
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 60s ./internal/domainpolicy/... -run '^TestChartPackEndToEnd' && uvx vantage-check docs/design/portable-domain-packs.md docs/design/portable-domain-packs-plan.md`
- **Criteria:**
  - **c1:** End-to-end test stages a `chart` pack (`pack.toml`, charter `definition.json` with `queued -> reviewed -> published` and `completes: "hook"` / `hooks.argv: ["chart-hook"]`, `artifact-review.toml` loop under `loops`, `escalation`, `checks`, `watch`, and `0600` `credentials.toml` binding `chart_api`) in a temp directory with no `.git` directory, proves `tillr pack resolve --json` is deterministic, and drives an item through queue -> P1 check loop -> P2 escalation -> `chart-hook` completion.
  - **c2:** Inside `chart-hook`, the test asserts that declared `chart_api` is injected while unrelated ambient secret env vars (`GITHUB_TOKEN`, `OPENAI_API_KEY`, `AWS_SECRET_ACCESS_KEY`) are stripped, and that a simulated hook failure redacts the `chart_api` secret value from recorded logs/events.
  - **c3:** [`portable-domain-packs.md`](./portable-domain-packs.md) (including Decision Ledger `Built` statuses for `D-PDP1`–`D-PDP5`) and `docs/design/portable-domain-packs-plan.md` are updated to `stage: BUILT`, and `uvx vantage-check` exits `0` on both files.
