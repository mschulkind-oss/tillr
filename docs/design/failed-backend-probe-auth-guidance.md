---
title: "Add clear authentication guidance to failed backend probes"
status: accepted
stage: DECIDED
stage-since: 2026-12-24
updated: 2026-12-24
tags:
  - tillr
  - drain
  - backends
  - alarms
  - watch
  - auth
  - design
summary: "Split the conflated authFailure regex in tools/tillr-drain/alarms/closed_mover.go into one pure shared authentication classifier (ClassifyProbeAuth and GuidanceForBackend) whose non-transient union is mathematically identical to existing TransientSummary so retry policy never changes, require positive authentication evidence before showing managed-settings or login reauthentication guidance, record optional failure_class and guidance only on failed authentication drain.backend-probe events, project them across alarms, waiting rows, tillr drain why, FailedProbePacket, and Observatory without altering non-auth handling, and add backwards-compatible {{event.<path> ?? <default>}} watch placeholder fallback so the single drain-backend-closed watch rule surfaces auth guidance on auth failures and retains meaningful default guidance on non-auth and legacy events."
depends-on:
  - ../reference/operating-rulings.md
  - tillr-closed-backend-probe.md
vantage:
  status-chip: true
---

# Add clear authentication guidance to failed backend probes

**Status:** 2026-12-24. Nothing built. Ground truth verified on `99e03eb9a94d2eeae843b651ce11469240364e68` and re-audited on `b5c7a489e62926ee7411899a7e63f5bdf3c7e920`: `git diff --stat 99e03eb9a94d2eeae843b651ce11469240364e68..b5c7a489e62926ee7411899a7e63f5bdf3c7e920 -- tools/tillr-drain/alarms/closed_mover.go tools/tillr-drain/internal/policy/backend_probe_record.go tools/tillr-drain/internal/policy/backend_availability.go tools/tillr-drain/internal/policy/closed_backend_probe.go tools/tillr-drain/internal/policy/closed_backend_escalation.go tools/tillr/watch/bundle.go tools/tillr/watch/lint_rules.go tools/tillr-watch/rules/drain-backend-closed.toml tools/tillr-view/web/src/models/types.ts tools/tillr-view/web/src/components/BackendAlarms.tsx` returned no changed files on 2026-12-24. Zero open questions remain under [operating ruling Section 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents).

**Design settlement:** Accepted at `stage: DECIDED` with zero unanswered question directives. On 2026-12-24, `tillr-item sync --check-plan docs/design/failed-backend-probe-auth-guidance-plan.md --root . --json` returned zero findings and retained the companion plan at `status: accepted`, `stage: DECIDED`, and `planning-actions: none`. Implementation is tracked by single-slice task `bpa1` in the [companion build plan](./failed-backend-probe-auth-guidance-plan.md).

> **In short.** When a closed-backend smoke probe fails with positive authentication evidence — including Claude's organization remote managed settings login error — tillr identifies the authentication failure once in `alarms.ClassifyProbeAuth`, records `failure_class: "auth"` and safe manual reauthentication `guidance` on the failed `drain.backend-probe` event, and surfaces both across alarms, waiting rows, `tillr drain why`, escalation packets, Observatory, and the single `drain-backend-closed` watch rule. Existing retry policy (`TransientSummary` / `TransientProbeFailure`), non-authentication failure paths (quota/billing, transient transport, unrecognized, `falsified-by-repeat`), credential redaction, and default watch guidance on older events remain intact, with no automatic login, no model fallback, and no repeated unchanged-input authentication probes.

**Why it matters.** A consumer reported a Claude probe failing with `Your organization requires remote managed settings to load, but they could not be loaded. Run claude auth login.` (Flapboard `TILLR-173`, historical consumer probe `20261213T064550.933421209Z`, alert `alrt-170cb95b58328c2ea59c463a8aa93c65`, later closing run `run-heavy-repair-check-lint-ci-9-a1-n1`). Today `authFailure` in [`closed_mover.go`](../../tools/tillr-drain/alarms/closed_mover.go) suppresses transient retries, yet conflates authentication with billing/quota and exposes neither an `auth` label nor a reauthentication action, forcing operators to reconstruct an authentication failure from a generic closed-backend alarm.

**The shape.** One pure authentication classifier in [`closed_mover.go`](../../tools/tillr-drain/alarms/closed_mover.go) (partitioning the exact existing `authFailure` tokens so `TransientSummary` is unchanged on every input), optional auth-only `failure_class` and `guidance` fields on failed `drain.backend-probe` events and read projections, and a backwards-compatible `{{event.<path> ?? <default>}}` fallback in [`bundle.go`](../../tools/tillr/watch/bundle.go) / [`lint_rules.go`](../../tools/tillr/watch/lint_rules.go) so the single [`drain-backend-closed.toml`](../../tools/tillr-watch/rules/drain-backend-closed.toml) rule never renders `"unknown"` for absent guidance.

**Cost.** Two optional additive fields (`failure_class`, `guidance`) populated only on authentication probe failures across `BackendProbePayload`, `ProbeStatus`, `FailedProbePacket`, and Observatory `BackendProbeStatus`, plus a small default-value fallback in watch guidance rendering; zero schema migrations, zero new watch rule IDs, and zero changes to retry policy or non-auth operator handling.

**Start at [Section 2](#2-single-pure-authentication-classifier-with-unchanged-retry-policy-d-bpa1)** — the exact token partition proving `TransientSummary` stays invariant and requiring positive authentication evidence before showing reauthentication guidance.

**Needs your ruling:** None. All decisions below (`D-BPA1`–`D-BPA5`) are **designer's decisions** (from an operator request) in the [Decision Ledger](#decision-ledger) that the owner may overturn.

**Reads with:** [`failed-backend-probe-auth-guidance-plan.md`](./failed-backend-probe-auth-guidance-plan.md) (companion implementation plan), [`tillr-closed-backend-probe.md`](./tillr-closed-backend-probe.md) (parent closed-backend probing design whose Slices 1–6 are built on `main`), [`operating-rulings.md`](../reference/operating-rulings.md) (standing owner rulings), and [Roadmap](../roadmap.md#milestone-2-active-consumer-bugs-and-unattended-drain-polish) (Milestone 2 routing).

---

## 1. Ground truth on `99e03eb9a94d2eeae843b651ce11469240364e68`

Inspection of `HEAD` (`99e03eb9a94d2eeae843b651ce11469240364e68`) establishes five facts:

- **Conflated private regex.** [`closed_mover.go`](../../tools/tillr-drain/alarms/closed_mover.go) defines a private `authFailure` regex combining authentication terms (`unauthorized`, `forbidden`, `\b40[13]\b`, `credential`, `invalid api key`, `expired`, `permission denied`, `not logged in`, `login`) with billing/quota terms (`billing`, `payment`, `subscription`, `quota`), and exports only `TransientSummary(summary string) bool`. Running `rg -n 'remote managed settings|claude auth login|failure_class' tools/` returns zero matches.
- **No auth label or guidance on probe events or read models.** `BackendProbePayload` in [`backend_probe_record.go`](../../tools/tillr-drain/internal/policy/backend_probe_record.go), `ProbeStatus` in [`closed_mover.go`](../../tools/tillr-drain/alarms/closed_mover.go), `FailedProbePacket` in [`closed_backend_escalation.go`](../../tools/tillr-drain/internal/policy/closed_backend_escalation.go), and `BackendProbeStatus` in [`types.ts`](../../tools/tillr-view/web/src/models/types.ts) carry only `success`, `trigger`, `actor`, `at`, and `summary`.
- **Subprocess probe recording already redacts credentials.** `probeBackendProvenance` in [`backend_availability.go`](../../tools/tillr-drain/internal/policy/backend_availability.go) runs `ProbeSummary` (`RedactCredentials`, one-line folding, `512`-byte UTF-8 cap) and `WriteProbeEvidence` (mode `0600` under `.tillr/loop/backend-probe/`). `recordFalsifiedProbe` in [`closed_backend_probe.go`](../../tools/tillr-drain/internal/policy/closed_backend_probe.go) records `falsified-by-repeat` without running a subprocess (`D-BP4`).
- **Generic fallback commands and blocked-seat guidance.** `closedMover` in [`closed_mover.go`](../../tools/tillr-drain/alarms/closed_mover.go) falls back to generic `defaultOperator` text when no open alert episode supplies an action, and `PrepareClosedBackendAlert` in [`closed_backend_escalation.go`](../../tools/tillr-drain/internal/policy/closed_backend_escalation.go) builds a generic `ActionNeeded` string when `SelfRepairBlockedSeats` is non-empty.
- **Literal placeholder rendering in watch rules.** `renderGuidanceLine` in [`bundle.go`](../../tools/tillr/watch/bundle.go) expands `{{event.<path>}}` via `formatEventValue` and renders any missing or empty field as `"unknown"`, while `validGuidancePlaceholder` in [`lint_rules.go`](../../tools/tillr/watch/lint_rules.go) rejects whitespace inside `event.<path>`. Interpolating `{{event.guidance}}` directly into [`drain-backend-closed.toml`](../../tools/tillr-watch/rules/drain-backend-closed.toml) without fallback support would render literal `"unknown"` as an operator action on older failed-probe events and non-auth probes.

### Why zero open questions are needed

Standing rulings settle every policy call under [operating ruling Section 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents):

- **No model fallback (`R-BP2`):** [`tillr-closed-backend-probe.md`](./tillr-closed-backend-probe.md#decision-ledger) forbids falling back to another model or backend.
- **Immediate escalation without repeated unchanged-input auth probes ([`OQ-BP1`](./tillr-closed-backend-probe.md#decision-ledger)):** Authentication failures never enter transient backoff and never re-probe automatically under an unchanged `inputs_digest`.
- **No automatic login or remedies (`R-BP4`):** Neither the drain loop, the watcher, nor the triage seat executes login commands or modifies credentials.
- **Single-classifier reuse and retry invariance:** Partitioning the existing `authFailure` regex into one shared pure classifier without altering `TransientSummary`, non-auth operator paths, or episode rule IDs is standard engineering with no product contradiction.

---

## 2. Single pure authentication classifier with unchanged retry policy (`D-BPA1`)

**`D-BPA1` *(designer's decision, from an operator request; the owner may overturn it)*.** Partition the existing `authFailure` regex in [`closed_mover.go`](../../tools/tillr-drain/alarms/closed_mover.go) into one pure exported authentication classifier, `ClassifyProbeAuth(trigger, summary string) ProbeAuthClassification`, plus one exported label constant `ProbeFailureAuth = "auth"`. No second classifier is introduced anywhere in the repository, and `TransientSummary` / `TransientProbeFailure` keep identical retry decisions on every possible input.

### 2.1 Exact token partition and retry-policy invariance

Replace the single private `authFailure` regex in [`closed_mover.go`](../../tools/tillr-drain/alarms/closed_mover.go) with three private regexes whose boolean union is **mathematically identical** to the existing `authFailure` regex:

| Regex | Exact pattern | Role |
| :--- | :--- | :--- |
| `explicitLoginFailure` | `(?i)(?:\bclaude\s+)?\bauth\s+login\b\|not logged in` | Unambiguous login/reauthentication requirement (strict subset of existing `not logged in\|login`) |
| `quotaBillingFailure` | `(?i)billing\|payment\|subscription\|quota` | Existing non-transient quota/billing terms; suppresses auth classification for mixed messages such as `"subscription expired"`, `"403 quota exceeded"`, or `"billing error: login to update payment"` |
| `generalAuthFailure` | `(?i)unauthori[sz]ed\|forbidden\|\b40[13]\b\|credential\|invalid[ _-]?(?:api[ _-]?)?key\|expired\|permission denied\|login` | Remaining existing authentication/credential terms |

Two additional read-only detail matchers are evaluated **strictly after** positive authentication evidence is already established and **never** participate in `TransientSummary`:

| Regex | Exact pattern | Role (only when positive auth matched) |
| :--- | :--- | :--- |
| `managedSettingsHint` | `(?i)remote managed settings\|managed settings.{0,80}(?:could not be loaded\|failed to load\|requires?)` | Sets `ManagedSettings = true` so guidance explains why reauthentication is needed |
| `claudeAuthLoginCmd` | `(?i)\bclaude\s+auth\s+login\b` | Sets `LoginCommand = "claude auth login"` using a static allowlisted literal; untrusted stdout is never interpolated |

`transientFailure` remains **character-for-character unchanged**:

```text
(?i)time(d)? ?out|deadline|connection (reset|refused|closed)|econn|\beof\b|network|unreachable|temporar|\b5\d\d\b|overloaded|rate.?limit|\b429\b|try again|dns|tls|no such host
```

### 2.2 Positive authentication evidence and `TransientSummary` invariance

`ClassifyProbeAuth(trigger, summary string) ProbeAuthClassification` operates strictly on the **already-redacted** summary (never raw stdout) and evaluates:

1. **Falsified guard excluded:** If `strings.TrimSpace(trigger) == probeFalsified` (`"falsified-by-repeat"`), return zero `ProbeAuthClassification{}` (`FailureClass == ""`). A falsified-by-repeat event ran no subprocess and is not an authentication probe failure.
2. **Positive authentication evidence required:**
   ```text
   isAuth = explicitLoginFailure.MatchString(summary)
         || (!quotaBillingFailure.MatchString(summary) && generalAuthFailure.MatchString(summary))
   ```
   If `!isAuth`, return zero `ProbeAuthClassification{}` (`FailureClass == ""`).
3. **Auth details (only when `isAuth` is `true`):** Return `ProbeAuthClassification{FailureClass: ProbeFailureAuth, ManagedSettings: managedSettingsHint.MatchString(summary), LoginCommand: ...}` where `LoginCommand` is `"claude auth login"` if and only if `claudeAuthLoginCmd.MatchString(summary)` is `true`, and `""` otherwise.

`TransientSummary(summary string) bool` computes:

```text
nonTransient = ClassifyProbeAuth("", summary).FailureClass == ProbeFailureAuth
            || quotaBillingFailure.MatchString(summary)
return !nonTransient && transientFailure.MatchString(summary)
```

Because `(explicitLogin || (!quotaBilling && generalAuth)) || quotaBilling` simplifies identically to `explicitLogin || quotaBilling || generalAuth`, and every alternative in those three regexes is present in the existing `authFailure` regex (and vice versa), `TransientSummary(summary)` returns the **exact same boolean as `HEAD` on every string**:

- `"Your organization requires remote managed settings to load, but they could not be loaded. Run claude auth login."` → `FailureClass == "auth"`, `ManagedSettings == true`, `LoginCommand == "claude auth login"`, `TransientSummary == false`.
- `"Your organization requires remote managed settings to load, but they could not be loaded: connection timed out"` (settings-fetch timeout with no login/auth evidence) → `FailureClass == ""`, `TransientSummary == true` (no reauthentication guidance; keeps transient backoff).
- `"usage limit; connection reset"` → `FailureClass == ""`, `TransientSummary == true` (retry policy unchanged).
- `"quota exceeded: timeout"`, `"subscription expired"`, `"403 quota exceeded"`, `"billing error: please login to update payment"` → `FailureClass == ""`, `TransientSummary == false` (distinguished from auth; existing non-transient handling preserved).
- `"invalid api key [redacted]"`, `"401 unauthorized"` → `FailureClass == "auth"`, `ManagedSettings == false`, `LoginCommand == ""`, `TransientSummary == false`.
- `"login failed; run rm -rf /"` → `FailureClass == "auth"`, `ManagedSettings == false`, `LoginCommand == ""` (arbitrary stdout command never echoed).
- `"connection reset by peer"`, `"502 bad gateway"`, `"rate limit, try again"` → `FailureClass == ""`, `TransientSummary == true`.
- `"probe failed: exit 1"`, `""` → `FailureClass == ""`, `TransientSummary == false`.

`TransientProbeFailure(p BackendProbePayload) bool` and `decideClosedProbe` in [`closed_backend_probe.go`](../../tools/tillr-drain/internal/policy/closed_backend_probe.go) require **no retry-policy change**: `TransientProbeFailure` continues returning `false` when `p.Trigger == ProbeTriggerFalsified || p.Success`, and otherwise `alarms.TransientSummary(p.Summary)`.

### 2.3 Authentication-only guidance synthesis

`ProbeAuthClassification.GuidanceForBackend(backend string) string` is a pure function that returns `""` whenever `c.FailureClass != ProbeFailureAuth`. It prescribes **no new guidance** for quota, transient transport, unrecognized failures, or `falsified-by-repeat`. When `c.FailureClass == ProbeFailureAuth` (substituting `"the closed backend"` if `strings.TrimSpace(backend) == ""`), it returns one credential-free reauthentication sentence:

| Condition (`FailureClass == "auth"`) | Operator guidance sentence |
| :--- | :--- |
| `ManagedSettings && LoginCommand == "claude auth login"` | `Authentication failed (organization remote managed settings could not be loaded): reauthenticate backend <backend> manually (run \`claude auth login\` in the backend's environment); keep <backend> closed without automatic login or model fallback until verified.` |
| `ManagedSettings` (no allowlisted login command) | `Authentication failed (organization remote managed settings could not be loaded): reauthenticate backend <backend> manually in the backend's environment; keep <backend> closed without automatic login or model fallback until verified.` |
| `LoginCommand == "claude auth login"` (non-managed-settings) | `Authentication failed: reauthenticate backend <backend> manually (run \`claude auth login\` in the backend's environment); keep <backend> closed without automatic login or model fallback until verified.` |
| Other authentication/credential failure | `Authentication failed: refresh credentials or reauthenticate backend <backend> manually in the backend's environment; keep <backend> closed without automatic login or model fallback until verified.` |

---

## 3. Event recording, status projection, and watch guidance (`D-BPA2`, `D-BPA3`, `D-BPA4`)

### 3.1 Auth-only additive fields on `drain.backend-probe` (`D-BPA2`)

**`D-BPA2` *(designer's decision, from an operator request; the owner may overturn it)*.** Add two optional JSON fields (`failure_class` and `guidance`, both `omitempty`) to `BackendProbePayload` in [`backend_probe_record.go`](../../tools/tillr-drain/internal/policy/backend_probe_record.go), populated **only** when a subprocess probe fails with positive authentication evidence:

```json
{
  "failure_class": "auth",
  "guidance": "Authentication failed (organization remote managed settings could not be loaded): ..."
}
```

- **Pure vs. effectful split and one-writer rule:** `alarms.ClassifyProbeAuth` and `GuidanceForBackend` are pure functions with zero I/O or store access. Only `probeBackendProvenance` in [`backend_availability.go`](../../tools/tillr-drain/internal/policy/backend_availability.go) writes `FailureClass` and `Guidance` when `probeErr != nil`, strictly after `p.Summary = ProbeSummary(text)` has run `RedactCredentials`.
- **Non-auth, passing, and falsified events unchanged:** On passing probes (`Success == true`), non-authentication failed probes (quota, transient transport, unrecognized), and `recordFalsifiedProbe` (`falsified-by-repeat`, left untouched), both `FailureClass` and `Guidance` remain empty and are omitted from JSON.
- **Credential redaction invariant:** `ProbeSummary` redacts secrets before classification, `GuidanceForBackend` emits only static sentences plus the allowlisted `"claude auth login"` literal, and `WriteProbeEvidence` keeps writing mode-`0600` redacted output under `.tillr/loop/backend-probe/`.
- **Legacy store compatibility:** No SQLite migration is required. Go read projections derive `auth` class and guidance on the fly via `ClassifyProbeAuth(trigger, summary)` when reading older failed-probe events that lack `failure_class` / `guidance`.

### 3.2 Authentication visibility across status, mover, `why`, packet, and Observatory (`D-BPA3`)

**`D-BPA3` *(designer's decision, from an operator request; the owner may overturn it)*.** Project `failure_class` and `guidance` on authentication failures across every existing read surface while keeping non-authentication output and backoff behavior unchanged:

- **`ProbeStatus` and `closedMover` ([`closed_mover.go`](../../tools/tillr-drain/alarms/closed_mover.go)):**
  - Add `FailureClass string` (`json:"failure_class,omitempty"`) and `Guidance string` (`json:"guidance,omitempty"`) to `ProbeStatus`.
  - In `closedMover`, unmarshal optional `failure_class` and `guidance` from `drain.backend-probe` payloads. When `!last.p.Success`: if stored `failure_class == ProbeFailureAuth`, copy it (and stored `guidance`, falling back to `ClassifyProbeAuth(last.p.Trigger, last.p.Summary).GuidanceForBackend(backend)` if stored `guidance` is empty); if stored `failure_class == ""` (legacy event), fall back to `ClassifyProbeAuth(last.p.Trigger, last.p.Summary)` and populate `probe.FailureClass` / `probe.Guidance` **only** when `FailureClass == ProbeFailureAuth`. For non-auth failed probes, both fields stay empty.
  - Keep `closedMover`'s existing `PhaseBackoff` guard (`if last.p.Trigger != probeFalsified && TransientSummary(last.p.Summary)` and its attempt loop) completely unchanged.
  - `ProbeStatus.String()`:
    - When `p.Success` is `true`, or when both `p.FailureClass` and `p.Guidance` are empty, preserve the **exact existing output** (`failed <at> (<trigger>): <summary>`).
    - When `!p.Success` and `p.FailureClass != ""`, format the parenthetical as `(<trigger>, <failure_class>)` (or `(<failure_class>)` if `p.Trigger == ""`), followed by `": " + p.Summary` when non-empty and `"; guidance: " + p.Guidance` when `p.Guidance != ""`.
    - Because `Alarm.String()` ([`alarms.go`](../../tools/tillr-drain/alarms/alarms.go)), `alarmWaitingRows` / `alarmMover` ([`tools/tillr-view/alarms.go`](../../tools/tillr-view/alarms.go)), and `DescribeBackendHoldWithClosed` ([`internal/planner/backend_availability.go`](../../tools/tillr-drain/internal/planner/backend_availability.go), feeding `tillr drain why`) embed `ProbeStatus.String()`, every CLI alarm, waiting row, and `why` output surfaces the `auth` label and reauthentication action immediately on authentication failure while leaving non-auth rows unchanged.
  - Auth-only fallback mover commands in `closedMover`: **only** when `probe != nil && probe.FailureClass == ProbeFailureAuth && probe.Guidance != ""`:
    - In the fallback operator-session paths (no open `drain-backend-closed` episode, escalated with empty `action`, or default fallthrough), format command as `<probe.Guidance> Then verify recovery with tillr drain probe-backend --backend <backend>` (retaining `probe-backend` and `--backend <backend>`).
    - When `escalatedTo == ownerMover && question == ""`, format an auth-specific default owner question naming `probe.Guidance` and `backend`.
    - For all non-auth probes, keep existing `defaultOperator` and `"decide how to repair backend " + backend` byte-for-byte unchanged.
- **`FailedProbePacket` and `PrepareClosedBackendAlert` ([`closed_backend_escalation.go`](../../tools/tillr-drain/internal/policy/closed_backend_escalation.go)):**
  - Add `ProbeFailureClass string` (`json:"probe_failure_class,omitempty"`) and `ProbeGuidance string` (`json:"probe_guidance,omitempty"`) to `FailedProbePacket`.
  - Populate them in `PrepareClosedBackendAlert` **only** for failed authentication probes (from stored fields when `last.FailureClass == alarms.ProbeFailureAuth`, or via `alarms.ClassifyProbeAuth` fallback on legacy events when `last.FailureClass == ""`). Leave both empty on non-auth probes.
  - In `FailedProbePacket.Format()`, emit `probe_failure_class=<val>` and `probe_guidance=<val>` **only when non-empty**, keeping non-auth packet formatting byte-for-byte unchanged.
  - When `SelfRepairBlockedSeats` is non-empty and `pkt.ProbeFailureClass == alarms.ProbeFailureAuth && pkt.ProbeGuidance != ""`, prepend `pkt.ProbeGuidance` before `inspect <detail> and reopen with tillr drain probe-backend --backend <closedBackend>`; keep non-auth `ActionNeeded` unchanged.
  - In `FormatForTriage`, **only** when `pkt.ProbeFailureClass == alarms.ProbeFailureAuth`, add a concise callout noting that authentication failed and directing triage to escalate to `owner` under [`D-BP7`](./tillr-closed-backend-probe.md#decision-ledger) with the reauthentication guidance rather than filing an in-repo repair item.
- **Observatory ([`types.ts`](../../tools/tillr-view/web/src/models/types.ts), [`BackendAlarms.tsx`](../../tools/tillr-view/web/src/components/BackendAlarms.tsx)):**
  - Add optional `failure_class?: string` and `guidance?: string` to `BackendProbeStatus`.
  - Render `failure_class` inside the trigger parenthetical when present (e.g. `(closing-outcome, auth)`, or `(auth)` when `trigger` is absent) and append `; guidance: {alarm.probe.guidance}` when present; leave rendering byte-for-byte unchanged when both fields are absent.

### 3.3 Single `drain-backend-closed` watch rule with meaningful default fallback (`D-BPA4`)

**`D-BPA4` *(designer's decision, from an operator request; the owner may overturn it)*.** Keep the single `drain-backend-closed` watch rule in [`drain-backend-closed.toml`](../../tools/tillr-watch/rules/drain-backend-closed.toml), and add backwards-compatible default-value fallback `{{event.<path> ?? <default>}}` in [`bundle.go`](../../tools/tillr/watch/bundle.go) and [`lint_rules.go`](../../tools/tillr/watch/lint_rules.go) so missing or omitted `failure_class` and `guidance` fields never render `"unknown"` as an operator action.

- **Watch placeholder fallback contract ([`bundle.go`](../../tools/tillr/watch/bundle.go), [`lint_rules.go`](../../tools/tillr/watch/lint_rules.go)):**
  - In `renderGuidanceLine`, when an `event.` token contains `" ?? "` (`pathPart, fallback, hasFallback := strings.Cut(name, " ?? ")`): validate `pathPart` with the existing rules (non-empty, not prefixed with `"event."`, no whitespace, `validEventPath(pathPart)`) and require `strings.TrimSpace(fallback) != ""`.
  - Extract a small `formatEventValueOr(v any) (string, bool)` helper (with `formatEventValue` delegating to it and returning `"unknown"` on `!ok`). Present values — including `false`, `0`, and literal `"unknown"` strings — return `(val, true)` and are rendered verbatim; only missing/nil/empty/unsupported values return `("", false)` and substitute `fallback` when `hasFallback` is `true` (or `"unknown"` when `!hasFallback`).
  - In `validGuidancePlaceholder` ([`lint_rules.go`](../../tools/tillr/watch/lint_rules.go)), split `event.` tokens on `" ?? "`, validate `pathPart` identically to today, and require non-empty trimmed `fallback` when `hasFallback` is `true`. Because `validGuidancePlaceholder` already rejects whitespace inside `event.<path>`, `" ?? "` cannot collide with any existing valid literal key; existing `extractGuidancePlaceholders` continues rejecting nested `{`/`}`, and projection-only rules continue rejecting `event.` placeholders.
- **Updated `[rule.guidance]` in [`drain-backend-closed.toml`](../../tools/tillr-watch/rules/drain-backend-closed.toml):**
  - `summary`: `"Backend {{subject}} {{event.failure_class ?? probe}} failure after closing run {{event.closing_run_id}}: {{event.summary}}."`
  - `check`: unchanged (both existing inspection steps remain verbatim).
  - `do`:
    1. `"{{event.guidance ?? Fix any underlying fault on the closed backend without falling back to another model or backend.}}"`
    2. `"Exercise {{subject}}'s real harness and route and record reopening with tillr drain probe-backend --store <path> --backend {{subject}} -- <smoke-check>."`
- **Behavior across all three event shapes:**
  - **Authentication failure event (`failure_class: "auth"`, `guidance: "..."`):** `summary` identifies `Backend <subject> auth failure ...` and `do[0]` renders the exact reauthentication action ahead of the `tillr drain probe-backend` verification step in `do[1]`.
  - **Non-authentication failure event (quota, transport, unrecognized, `falsified-by-repeat` — fields omitted):** `summary` renders `Backend <subject> probe failure ...` and `do[0]` + `do[1]` preserve the exact existing default operator guidance with zero `"unknown"` tokens.
  - **Older / legacy / synthetic failed-probe event (e.g. historical store rows or `TestDrainBackendClosedRule` without `failure_class` / `guidance`):** renders the same meaningful default guidance in `summary` and `do[0]` + `do[1]`, never `"unknown"`.
- **Why one rule instead of two:** `closedMover`, `alert_triage.go`, `holdalert.go`, `tools/tillr/watch/escalation.go`, and `TestShippedBackendClosedRuleWithRealProducers` all key on `rule_id == "drain-backend-closed"`. Keeping one rule preserves episode deduplication across probe retries and avoids duplicating classification predicates in TOML.

---

## 4. Boundaries, invariants, failure modes, and what done looks like (`D-BPA5`)

### 4.1 Explicit non-goals and sibling item boundaries (`D-BPA5`)

**`D-BPA5` *(designer's decision, from an operator request; the owner may overturn it)*.** This change owns authentication-specific failed-probe visibility only:

- **Forbidden behaviors:** Never run `claude auth login` or any automatic login/credential refresh; never fall back to another model or backend (`R-BP2`); never change retry policy for any existing summary string; never repeat an automatic authentication probe while `inputs_digest` is unchanged ([`OQ-BP1`](./tillr-closed-backend-probe.md#decision-ledger)); never expose unredacted credentials in `summary`, `guidance`, or alarms; never invent a second classifier.
- **Preserved non-auth paths:** Do not prescribe new guidance for quota, transient transport, unrecognized, or `falsified-by-repeat` failures, and do not modify `closedMover`'s `PhaseBackoff` guard or `recordFalsifiedProbe`.
- **Sibling item boundaries:**
  - `item-request-d7b76087c4` owns global-close and `falsified-by-repeat` policy changes (`D-BP4`). This change does not touch `recordFalsifiedProbe`, `decideClosedProbe`, or closure scoping.
  - `item-request-489657808e` owns representative worker-path recovery probes. This change does not modify adapter `--probe` execution paths or prompts.
  - Consumer credential repair and binary rollout belong to the consumer repository and are outside source verification.

### 4.2 Concurrency, ordering, and failure paths

- **Concurrency:** No new shared mutable state or goroutines are added. `RunClosedBackendProbes` continues serializing probes per backend outside SQLite write transactions, and `probeBackendProvenance` remains the sole subprocess writer of `drain.backend-probe`, discarding stale probes whose `ExpectClosingSeq` no longer matches `closingOutcome(tx, backend)`.
- **Failure paths and degenerate inputs:**
  - Empty or whitespace-only summary: `ClassifyProbeAuth` returns zero (`FailureClass: ""`, `Guidance: ""`), `TransientSummary` returns `false`, watch `do[0]` renders the meaningful default guidance (never `"unknown"`).
  - Settings-fetch timeout without login/auth evidence (e.g. `Your organization requires remote managed settings to load, but they could not be loaded: connection timed out`): `ClassifyProbeAuth` returns zero (not `auth`), `TransientSummary` returns `true` (bounded backoff intact), no reauthentication guidance shown.
  - `usage limit; connection reset`: `ClassifyProbeAuth` returns zero, `TransientSummary` returns `true` (retry policy intact).
  - Unredacted secrets mixed with managed-settings output (e.g. `Authorization: Bearer ...` or `api_key=...` alongside `Your organization requires remote managed settings to load, but they could not be loaded. Run claude auth login.`): `ProbeSummary` redacts every secret before classification, `WriteProbeEvidence` writes mode-`0600` redacted output, and `Guidance` emits only the static sentence with allowlisted `claude auth login`.
  - Arbitrary shell command in stdout (e.g. `login failed; run rm -rf /`): classifies as `auth`, `LoginCommand` stays `""`, arbitrary command is never echoed into `guidance`.
  - Legacy `drain.backend-probe` rows lacking `failure_class` / `guidance`: Go readers derive `auth` class and guidance on the fly for auth summaries and keep non-auth rows unchanged; `drain-backend-closed.toml` renders meaningful default guidance via `??` rather than `"unknown"`.
  - Successful recovery: once credentials are repaired externally and a manual or input-change probe exits 0, `probeBackendProvenance` records `success: true` with empty `failure_class` / `guidance`, reopens the backend and any active quota window, clears `backend-closed` / `judge-backend-unavailable` alarms, and resolves the `drain-backend-closed` watch episode (`condition-cleared`).

### 4.3 What done looks like

An operator inspecting a backend closed by the quoted consumer managed-settings error (`Your organization requires remote managed settings to load, but they could not be loaded. Run claude auth login.`) observes all six outcomes without real credentials:

1. `drain.backend-probe` records `success: false`, `failure_class: "auth"`, redacted `summary`, and `guidance` naming manual reauthentication (`claude auth login`) with no leaked secrets.
2. `TransientSummary`, `TransientProbeFailure`, and `decideClosedProbe` return unchanged retry decisions on every existing class — no backoff or repeated automatic probe under unchanged `inputs_digest` for the managed-settings auth fixture, while `"usage limit; connection reset"` and `"remote managed settings ... connection timed out"` remain transient.
3. `tillr view alarms` (text and JSON), `tillr view waiting`, `tillr drain why`, `FailedProbePacket`, and Observatory `BackendAlarms` all identify the failure as `auth` with the reauthentication guidance rather than quota exhaustion or transient transport backoff, while non-auth probe outputs (quota, transport, unrecognized, `falsified-by-repeat`) remain unchanged.
4. `drain-backend-closed` watch alerts render `auth failure` in `summary` and the reauthentication action in `do[0]` on auth events, while rendering meaningful default guidance (never `"unknown"`) on non-auth and older/legacy failed-probe events under the single `drain-backend-closed` rule ID.
5. Credential redaction holds when secrets appear alongside managed-settings output, and non-allowlisted commands in stdout are never echoed into `guidance`.
6. A subsequent passing probe reopens the backend, clears alarms, and resolves the `drain-backend-closed` episode, and `just pack-sync-test` passes with `yolo-packs/tillr/` synced.

---

## Decision Ledger

All rows `D-BPA1` through `D-BPA5` are the designer's decisions from an operator request (`TILLR-173`, `item-request-f4ce0d4db2`); the owner may overturn any of them. No owner ruling is invented or attributed.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-BPA1"></a>D-BPA1 | **Designer's decision (from an operator request); the owner may overturn it.** Partition the existing private `authFailure` regex in `tools/tillr-drain/alarms/closed_mover.go` into `explicitLoginFailure`, `quotaBillingFailure`, and `generalAuthFailure` (whose union is mathematically identical to existing `authFailure` so `TransientSummary` and `TransientProbeFailure` keep identical retry decisions on all inputs), and export `ProbeFailureAuth = "auth"`, pure `ClassifyProbeAuth(trigger, summary)` requiring positive authentication evidence before setting `ManagedSettings` or allowlisted `LoginCommand = "claude auth login"`, and pure auth-only `GuidanceForBackend(backend)` returning `""` for non-auth failures. **Rejected:** adding a second classifier, expanding non-transient suppression tokens (which would alter retry policy for inputs like `"usage limit; connection reset"`), matching bare `"remote managed settings"` without positive auth evidence, or prescribing new guidance for quota/transport/unrecognized/`falsified-by-repeat` failures. | 2026-12-24, designer | [Section 2](#2-single-pure-authentication-classifier-with-unchanged-retry-policy-d-bpa1) | No |
| <a id="D-BPA2"></a>D-BPA2 | **Designer's decision (from an operator request); the owner may overturn it.** Add optional `failure_class` and `guidance` (`omitempty`) fields to `BackendProbePayload` (`drain.backend-probe`), populated only on failed authentication probes by `probeBackendProvenance` strictly after `ProbeSummary` credential redaction, leaving passing probes, non-auth failures, and `recordFalsifiedProbe` untouched, with read-side fallback to `ClassifyProbeAuth` for legacy store events. **Rejected:** adding a new event kind, requiring a SQLite migration, or modifying `recordFalsifiedProbe`. | 2026-12-24, designer | [Section 3.1](#31-auth-only-additive-fields-on-drainbackend-probe-d-bpa2) | No |
| <a id="D-BPA3"></a>D-BPA3 | **Designer's decision (from an operator request); the owner may overturn it.** Project `failure_class` and `guidance` for authentication failures across `ProbeStatus`, `ProbeStatus.String()`, `closedMover` fallback commands/owner question, `FailedProbePacket` (plus blocked-seat `ActionNeeded` and `FormatForTriage`), and Observatory `BackendProbeStatus` / `BackendAlarms.tsx`, while keeping `closedMover`'s `PhaseBackoff` guard and all non-authentication formatting byte-for-byte unchanged. **Rejected:** modifying `PhaseBackoff` guard semantics or altering non-auth operator handling. | 2026-12-24, designer | [Section 3.2](#32-authentication-visibility-across-status-mover-why-packet-and-observatory-d-bpa3) | No |
| <a id="D-BPA4"></a>D-BPA4 | **Designer's decision (from an operator request); the owner may overturn it.** Keep the single `drain-backend-closed` watch rule in `tools/tillr-watch/rules/drain-backend-closed.toml`, add strictly backwards-compatible `{{event.<path> ?? <default>}}` fallback support in `tools/tillr/watch/bundle.go` (`renderGuidanceLine`, `formatEventValueOr`) and `tools/tillr/watch/lint_rules.go` (`validGuidancePlaceholder`), and interpolate `{{event.failure_class ?? probe}}` in `summary` and `{{event.guidance ?? Fix any underlying fault on the closed backend without falling back to another model or backend.}}` in `do[0]` ahead of the static `tillr drain probe-backend` verification line in `do[1]`. **Rejected:** allowing older/non-auth failed-probe events to render `"unknown"` in `do[0]`, or splitting into a second watch rule ID (which would break rule-ID consumers and episode deduplication). | 2026-12-24, designer | [Section 3.3](#33-single-drain-backend-closed-watch-rule-with-meaningful-default-fallback-d-bpa4) | No |
| <a id="D-BPA5"></a>D-BPA5 | **Designer's decision (from an operator request); the owner may overturn it.** Restrict scope to authentication-specific failed-probe visibility; preserve no automatic login, no model fallback (`R-BP2`), no repeated unchanged-input auth probes ([`OQ-BP1`](./tillr-closed-backend-probe.md#decision-ledger)), and leave global-close/`falsified-by-repeat` policy (`item-request-d7b76087c4`) and worker-path recovery probes (`item-request-489657808e`) untouched. | 2026-12-24, designer | [Section 4.1](#41-explicit-non-goals-and-sibling-item-boundaries-d-bpa5) | No |
