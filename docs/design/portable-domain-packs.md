---
title: "Portable domain packs, lockfile SHA pinning, no-fork overrides, and secret-by-pointer credentials"
author: "Agent"
date: 2026-12-06
status: in-review
stage: DESIGN
next: "Rule OQ-PDP1 (pack.toml field alignment) after statemap, P1, and P2 complete, then author the implementation plan."
depends-on:
  - declarative-domain-policy.md#OQ-DDP1
  - declarative-review-loops.md
  - declarative-escalation-ladders.md
  - tillr-core-and-git-landing.md
tags: [tillr, design, packs, overrides, credentials, gascity-borrowing, chart]
summary: "P3 sub-design (after statemap, P1, and P2): packages charters, declarative loops, escalation ladders, checks, watch rules, and prompt assets into lockfile-pinned domain packs (pack.toml + packs.lock) with [[patches.*]] no-fork overrides and secret-by-pointer credentials.toml, extracting git-landing out of core so chart ships as a first-class peer pack."
vantage:
  status-chip: true
---

# Package charters, loops, ladders, and checks into SHA-pinned domain packs with no-fork overrides

**Status:** 2026-12-06. Nothing built; grounded against `HEAD` (`de776483884a`) and [`gascity-borrowing.md`](../research/gascity-borrowing.md). Priority **P3** after `statemap` core migrations, P1, and P2.

> **In short.** Bundling a consumer's charter (`definition.json`), P1 review loops, P2 escalation ladders, checks, watch rules, and prompt assets into a SHA-pinned **domain pack** (`pack.toml` + `packs.lock`) with `[[patches.*]]` no-fork overrides and secret-by-pointer `credentials.toml` completes the extraction of `git-landing` from `tillr` core and makes non-Git consumers like **`chart`** first-class, reproducible, zero-fork peers.

**Why it matters.** Without a pack layer, every repository or team that wants shared review loops, compliance rulebooks, escalation ladders, or a non-Git lifecycle (`chart`) has to copy-paste files across repos or fork `tillr`. Borrowing Gas City Packs v2's manifest, lockfile pinning, `[[patches]]` overrides, and secret-by-pointer credentials solves distribution cleanly **without** coupling `tillr` to `gc`'s runtime or Dolt.

**The shape.** A conventional pack directory (`pack.toml` + reserved subdirs), a deterministic resolver + `packs.lock` SHA-256/commit verifier, a `[[patches.*]]` no-fork override merger, a secret-by-pointer `credentials.toml` loader, and `git-landing` embedded as the default built-in pack.

**Cost.** Adds a `tools/tillr/pack` package and `tillr pack {sync,lock,check,resolve}` CLI subcommands, and moves the embedded `git-landing` charter, workflows, loops, escalation tables, and watch rules into one built-in pack directory compiled into the binary.

**Start at [§2](#2-domain-pack-layout-and-packslock)** for the pack layout and pinning rules, and [§5](#5-peer-packs-git-landing-extracted-vs-chart) for the `git-landing` vs. `chart` comparison.

**Needs your ruling:** [`OQ-PDP1`](#OQ-PDP1) (plus umbrella format choice [`OQ-DDP1`](./declarative-domain-policy.md#OQ-DDP1)).

**Reads with:** [`declarative-domain-policy.md`](./declarative-domain-policy.md) (umbrella boundary), [`gascity-borrowing.md`](../research/gascity-borrowing.md) (Gas City Packs v2 audit), [`declarative-review-loops.md`](./declarative-review-loops.md) (P1), [`declarative-escalation-ladders.md`](./declarative-escalation-ladders.md) (P2), and [`tillr-core-and-git-landing.md`](./tillr-core-and-git-landing.md) (charter split).

---

## 1. Non-Goals (No `gc` Coupling)

This design borrows Gas City Packs v2's **best architectural ideas** (well-known directories, `packs.lock` commit pinning, binding-qualified names, `[[patches.*]]`, `[defaults]`, secret-by-pointer credentials) while explicitly **refusing** bi-directional Gas City runtime coupling ([`D-DDP1`](./declarative-domain-policy.md#D-DDP1)):

- `tillr` does not run `gc` services, tmux sessions, Dolt stores, or `gc` bead formulas.
- A `tillr` pack is validated strictly against `tillr`'s own schemas (`charter/definition.json`, P1 `loops/`, P2 `escalation/`, `checks/`, `watch/`).

---

## 2. Domain Pack Layout and `packs.lock`

### 2.1 Reserved directory layout

Every domain pack is a directory containing `pack.toml` (`schema = 1` for `tillr` packs) and zero or more reserved subdirectories (unknown top-level machine-readable directories are refused by `tillr pack check`):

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
description = "Repo-level composition over git-landing and org review pack."

[imports.base]
source = "builtin://git-landing"

[imports.org_review]
source = "https://github.com/example/agent-packs.git//pr-review"
version = "sha:9f2c8b4e1a7d3c6e5b0a8f1d2e3c4b5a6d7e8f9a"
```

- **Lockfile (`packs.lock`, committed to the repo):** Records the flattened transitive closure of every imported pack: `(binding, source, subpath, resolved_sha, tree_sha256)`.
- **Zero silent network fetches:** `tillr drain` and `tillr-gate` **never** run `git fetch` or float against a branch. Only explicit `tillr pack sync` / `tillr pack lock` touches the network, invoking the system `git` binary so `yolo-git` broker permissions apply transparently.
- **Cache location:** Extracted content-addressed pack trees live under `$XDG_CACHE_HOME/tillr/packs/` on a host or the jail's configured durable cache root (never `/tmp`).
- **Diamond conflict rule:** Two transitive imports naming the same `(source, subpath)` at different commit SHAs fail loudly at resolution time — never silently picking one.

---

## 3. Binding Namespaces, `[defaults]`, and No-Fork `[[patches.*]]`

Borrowed from Gas City's binding-qualified namespacing and `[[patches.agent]]`:

1. **Qualified identity (`<binding>.<name>`):** Every imported workflow, loop, escalation hold, check, and prompt fragment is addressed by its consumer-chosen binding (`org_review.security-check`). Two packs defining `reviewer` never collide.
2. **Pack `[defaults]`:** Fills unset fields on discovered items in the pack (e.g., default `check_timeout = "5m"`, default `append_fragments = ["repo-conventions"]`) without repeating them on every file.
3. **No-fork `[[patches.*]]` overrides:** Consumers customize an imported pack without copying or forking it:
   - `[[patches.loop]]` — override `seat`, `check_timeout`, `infra_retry_max`, `description_file`, or `vars` on a target `<binding>.<loop-id>`.
   - `[[patches.escalation]]` — override `on_timeout`, `timeout`, or append/reorder optional rungs on a target `<binding>.<ladder-id>`.
   - `[[patches.check]]` — disable an optional check (`enabled = false`) or adjust timeout; `--strict` attestation mode forbids user-local overrides from disabling required org checks.
   - Targeting a nonexistent `<binding>.<id>` is a hard validation error (catches silent drift when bumping a pack SHA).
4. **Precedence (lowest to highest):** Transitive imports (lexicographical binding order) -> direct `[imports]` -> repo-local files and `[[patches.*]]` -> user-local seat policy (seat-to-model mapping only; packs never hijack local API keys or quota shares, [`D-PDP1`](#D-PDP1)).

---

## 4. Secret-by-Pointer `credentials.toml` and Env Scrubbing

Borrowed from Gas City's `internal/gitcred` (`cmd_import_credential.go`), `internal/credentialprovider`, and `trust-boundaries.md` ([`D-PDP2`](#D-PDP2)):

- **Zero literal secrets in tracked config:** Pack manifests, workflows, and `credentials.toml` **never** hold raw tokens or passwords. `credentials.toml` (stored host/repo-local with mode `0600` or env-referenced) binds a named credential slot to a **pointer**:
  - `source = "env:<VAR_NAME>"` (validated against `^[A-Z_][A-Z0-9_]*$`),
  - `source = "file:<PATH>"` (must be `0600`, read at exec time), or
  - `source = "helper"` with `argv = ["..."]` (non-interactive JSON credential provider with secret-safe error codes and a `10s` timeout).
- **Literal-secret refusal:** `tillr pack check` and `tillr credential add` actively reject values matching secret prefixes (`ghp_`, `github_pat_`, `sk-`, `AKIA`, `xoxb-`, PEM headers) with a clear error directing the user to a pointer.
- **Ambient secret stripping:** Orchestrator-invoked pack commands and hooks strip inherited environment variables whose names contain `TOKEN`, `SECRET`, `PASSWORD`, `PRIVATE_KEY`, `API_KEY`, `ACCESS_KEY`, or `CREDENTIAL`, injecting *only* credentials explicitly declared in the pack's `requires_credentials = ["<slot>"]` and bound in `credentials.toml`. Failure logs redact resolved secret values before writing events.

---

## 5. Peer Packs: `git-landing` Extracted vs. `chart`

Once P3 lands, `tillr` core ships **zero** Git-landing logic outside the embedded `builtin://git-landing` pack:

| Dimension | `builtin://git-landing` (embedded default) | `chart` domain pack (non-Git consumer) |
| :--- | :--- | :--- |
| **Charter (`charter/definition.json`)** | `in-queue -> landed`, `completes: "landing"`, `document_paths: ["docs/**/*.md"]` | `queued -> reviewed -> published`, `completes: "hook"`, `hooks.argv: ["chart-hook"]` |
| **Loops (`loops/`)** | `post-gate-review.toml` (diff-review + compliance readers, worktree hygiene) | `artifact-review.toml` (schema validator + domain reviewer loop) |
| **Escalation (`escalation/`)** | `worker -> designer -> whale (optional) -> owner`; Git holds (`trunk-red`, `merge-conflict`, `gate-stall`) | `worker -> reviewer -> owner`; domain holds (`upstream-api-down`, `schema-check-stalled`) |
| **Checks & Watch (`checks/`, `watch/`)** | `tillr-gate` checks (`go-test-*`, `documents`, `scratch`, `citations`) + drain watch rules | `chart` artifact checks + `chart` SLA watch rules |
| **Credentials (`credentials.toml`)** | Optional `yolo-git` broker / GitHub token pointer for remote pack sync | `chart_api` pointer (`env:CHART_API_TOKEN` or `helper`) injected only into `chart-hook` |

---

## 6. Completeness and Operational Invariants

- **Degenerate inputs:** No `pack.toml` in a repo resolves cleanly to `builtin://git-landing`. Unknown keys in `pack.toml` or `packs.lock`, dangling `[[patches.*]]` targets, diamond SHA conflicts, or literal secrets fail `tillr pack check` with exit 2.
- **Defaults (with units):** `helper_timeout = "10s"`, cache dir `$XDG_CACHE_HOME/tillr/packs` (or the jail's configured durable cache root), lockfile path `packs.lock` beside `pack.toml`.
- **Trigger:** Network fetch runs **only** on explicit `tillr pack sync` / `tillr pack lock`; local verification (`tillr pack check`) runs on `tillr drain loop --check`, startup, and pass-boundary reload.
- **Concurrency & ordering:** Import bindings resolve in deterministic lexicographical order; pack cache extraction writes to a temp directory and atomically renames into `<cache>/<tree_sha256>` so concurrent readers never observe partial trees.
- **One writer:** Only `tillr pack lock` / `sync` writes `packs.lock` and the pack cache; `tillr-drain` and `tillr-gate` are strictly read-only consumers of resolved packs.
- **Existing state:** Existing repositories without `pack.toml` require zero changes and automatically load `builtin://git-landing`.
- **Forbidden behavior:** Core must never branch on pack name (`git-landing` vs. `chart`); remote imports must never float without a lockfile SHA during drain; packs must never override local model/quota seat policies or read undeclared ambient secrets.
- **What done looks like:** `tillr pack resolve --json` prints the deterministic resolved pack closure, tree digests, and patched policy; an end-to-end test runs a `chart` pack in a directory with no `.git` folder through queue -> P1 check loop -> P2 escalation -> hook completion.

---

## 7. Open Questions

1. 💬 **OQ-PDP1: Should `tillr` domain packs keep `pack.toml` and `packs.lock` field names aligned with Gas City Packs v2 where concepts overlap, or optimize purely for `tillr`?**

   <!-- vantage: question id=OQ-PDP1 leaning="Keep the overlapping outer envelope aligned ([pack], [imports.<binding>], packs.lock) while using tillr-native tables for loops, escalation, and charter — low cost and preserves future optional export without runtime coupling." -->

   We are not coupling `tillr` to `gc`'s runtime, so we are free to name every table in `pack.toml` however we like. Keeping the small overlapping envelope (`[pack]`, `[imports.<binding>]`, `packs.lock`) aligned with Gas City Packs v2 costs almost nothing and leaves the door open to share simple prompt/check packs later, whereas diverging freely avoids tracking any upstream naming conventions.

   - **Option A (Align outer envelope, `tillr`-native internals):** Use `[pack]`, `[imports.<binding>]`, `packs.lock`, and `[[patches.*]]` matching Gas City's conventions where they overlap, with `tillr`-native `charter/`, `loops/`, `escalation/` directories.
   - **Option B (Purely `tillr`-native naming):** Design `tillr-pack.toml` and `.tillr-pack.lock` strictly around `tillr` vocabulary with zero attention to Gas City field names.

   _Leaning:_ Keep the overlapping outer envelope aligned ([pack], [imports.<binding>], packs.lock) while using tillr-native tables for loops, escalation, and charter — low cost and preserves future optional export without runtime coupling.

   **Answer:**
   > _(empty — fill in when decided)_

---

## 8. Decision Ledger

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-PDP1"></a>`D-PDP1` | **Designer's decision (owner may overturn):** Local seat policy remains authoritative for backends, models, fallback chains, and quota shares; imported packs name capability seats only. | 2026-12-06 | [§3](#3-binding-namespaces-defaults-and-no-fork-patches) | not built |
| <a id="D-PDP2"></a>`D-PDP2` | **Designer's decision (owner may overturn):** Enforce secret-by-pointer `credentials.toml` with literal-token refusal and ambient secret-env stripping for all pack commands and hooks. | 2026-12-06 | [§4](#4-secret-by-pointer-credentialstoml-and-env-scrubbing) | not built |
| <a id="D-PDP3"></a>`D-PDP3` | **Designer's decision (owner may overturn):** Forbid silent network fetches during drain/gate runs; resolve remote packs strictly from `packs.lock` and the local content-addressed cache via system `git`. | 2026-12-06 | [§2.2](#22-packtoml-and-packslock-pinning) | not built |
