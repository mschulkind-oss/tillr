---
title: "A blocking MCP call can replace harness-specific landing suspension"
status: in-review
stage: DESIGN
updated: 2026-12-22
tags: [design, landing, mcp, harness, stock-backends]
summary: "Replace parked-tool-calls and promptless session replay with a stock MCP ending tool that validates, publishes an offer, blocks in the live harness process, and returns refusal text or a settled acknowledgement from the drain."
next: "Rule OQ-EMS1, OQ-BMLT4, and OQ-BMLT5, then finish startup capability probing (D-BMLT8), derived MCP timeouts (D-BMLT7), default activation, and Pi fork retirement."
depends-on:
  - ../reference/tillr-landing-call.md
  - ./landing-principles.md
vantage:
  status-chip: true
design-audit:
  content-sha256: "5303d406ad8a8ef8913fd847722ddfa9a8fe531f0645d69ee3fb3dd4aab0cca6"
  open-oqs:
    - OQ-BMLT4
    - OQ-BMLT5
    - OQ-EMS1
---

# A blocking MCP call can replace harness-specific landing suspension

**Status:** 2026-12-22. Opt-in `call-blocks` implementation (all 6 slices) has landed on `main` (verified against `c6e80200`). Default activation, startup capability probing ([`D-BMLT8`](#D-BMLT8)), derived MCP timeouts ([`D-BMLT7`](#D-BMLT7)), Pi fork retirement, and worker ending-call metadata ingestion remain unsettled pending [`OQ-EMS1`](#OQ-EMS1), [`OQ-BMLT4`](#OQ-BMLT4), and [`OQ-BMLT5`](#OQ-BMLT5). [`D-BMLT1`](#D-BMLT1)–[`D-BMLT8`](#D-BMLT8) in [the Decision Ledger](#decision-ledger) are designer's decisions that the owner may overturn; zero owner rulings are settled in this document.

> **In short.** Let a normal MCP ending tool stay blocked while `tillr-drain` gates, judges, and lands the committed offer. A refusal becomes the call's error result in the same live session; a success becomes a short acknowledgement followed by a stock harness hook, so no harness fork or promptless resume is needed.

**Why it matters.** `parked-tool-calls` is a compatibility tax paid to preserve warm sessions. Replacing process suspension with ordinary blocking keeps the same user experience while moving the special behavior into an MCP server and configured hooks that stock harnesses can run.

**The shape.** The worker calls `land`, `obstacle`, `no_change`, or `surface_work`; the MCP server owns local validation and one atomic offer write; the drain remains the sole gate, judge, and landing authority; a hook ends a settled successful session.

**Cost.** Each blocked ending call keeps its harness process and memory alive, requires a per-call timeout above the gate budget, and needs recovery logic for a harness or container dying while the drain is still settling the offer.

**Start at:** [Section 3](#3-call-blocks-moves-suspension-into-the-mcp-tool) for the protocol and ownership rules. [Section 5](#5-trade-offs-and-mitigations) carries the failure cases.

**Needs your ruling:** [`OQ-EMS1`](#OQ-EMS1) (worker ending-call metadata bounds, raised 2026-12-20 by [Land metadata limits, obstacle tool schemas, partial spend on reclaimed runs, and request split scope](./ending-metadata-and-partial-spend.md)), [`OQ-BMLT4`](#OQ-BMLT4) (which Pi fork or migration flags to drop), and [`OQ-BMLT5`](#OQ-BMLT5) (Pi cutover staging and `parked-tool-calls` retirement).

**Reads with:** [the current landing-call reference](../reference/tillr-landing-call.md) (the behavior this design replaces), [landing principles](./landing-principles.md) (the serial landing, gate, and fix-forward invariants that stay unchanged), [offer-check outer-wall pause](./offer-check-outer-wall-pause.md) (how pre-offer `offer-check` pauses share `pauseableWall` with [Section 5.2](#52-worker-timers)), and the [`git-lean` charter](../../config/tillr/charters/git-lean/README.md) (the smallest rollout lane).

---

## Implementation status

Verified 2026-12-22 against `c6e80200`; each SHA below is an ancestor of `HEAD` (`git merge-base --is-ancestor <sha> HEAD`). All 6 of 6 opt-in implementation slices have landed on `main`, alongside follow-on MCP tests and timer/trunk updates:

| Slice | Commit | Landed change |
| :--- | :--- | :--- |
| 1 | `251365af` | `call-blocks` ending capability and the `AwaitLandingResponse` / `IsBlockingCallPending` protocol helpers. |
| 2 | `ab605b0b` | Opt-in `--blocking` MCP landing-tool handler. |
| 3 | `e3fdebb9` | Worker timer pause (`pauseableWall` and `silenceWatchdog`) while a blocking landing call is pending (later generalized across ending capabilities for live `offer-check` runs in [`tools/tillr-run/run/offer_check_pause.go`](../../tools/tillr-run/run/offer_check_pause.go)). |
| 4 | `ba95a38e` | `tillr-drain` `EndingCallBlocks` settlement and post-commit `landing-answer.json`. |
| 5 | `56256cf5`, `5abd4804` | Pi adapter blocking mode, `preflight.sh`, and `keep-going.ts` endings. |
| 6 | `3fe7bef3`, `28189d21` | Claude launcher opts into `call-blocks`, and `call-blocks` lanes refuse promptless resume. |
| Follow-on | `055e61e9`, `1b393999`, `cad62056` | Blocking MCP JSON-RPC round-trip tests (`obstacle`, `no_change`, mismatched `call_id`), environment-owned Pi resolution removing `RollPi*` and `pi-build-agent-dir`, and removal of heavy-proof bisection and auto-revert (2026-12-22 rulings `99bc99fb`, `b1172a41`). |

**Still opt-in or unbuilt on `c6e80200`:**

- No checked-in `ending-capability` file declares `call-blocks` by default (`claude` and `native` declare `call-suspends`; `pi`, `agy`, and `muse` declare `footer`); selection remains opt-in through `TILLR_CALL_BLOCKS=1` or a staged `ending-capability=call-blocks`.
- `recordEndingCapabilities` ([`tools/tillr-drain/drain/landing_call.go`](../../tools/tillr-drain/drain/landing_call.go)) has no local `call-blocks` startup probe ([`D-BMLT8`](#D-BMLT8)) yet, and `probePiEndingCapability` still returns only `call-suspends` or `footer`.
- `AwaitLandingResponse` ([`tools/tillr-run/claude/blocking_landing.go`](../../tools/tillr-run/claude/blocking_landing.go)) inherits its caller context without enforcing a derived finite MCP timeout envelope ([`D-BMLT7`](#D-BMLT7)).
- [`pi-harness.sh`](../../tools/tillr-run/backends/pi/pi-harness.sh) still requires `PI_REQUIRED_FEATURES="parked-tool-calls"` unless `call-blocks` is selected.

[`OQ-BMLT1`](#OQ-BMLT1)–[`OQ-BMLT3`](#OQ-BMLT3) were withdrawn under [Section 2.2a of the operating rulings](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) and recorded as designer's decisions [`D-BMLT6`](#D-BMLT6)–[`D-BMLT8`](#D-BMLT8) (open to owner overturn). [`OQ-EMS1`](#OQ-EMS1), [`OQ-BMLT4`](#OQ-BMLT4), and [`OQ-BMLT5`](#OQ-BMLT5) remain open for owner ruling.

## 1. Problem and goal

### 1.1 Why parked calls exist

The current `call-suspends` capability buys one important behavior: after a worker offers a commit, gate or judge refusal returns as the result of that exact tool call. The worker therefore continues from a warm transcript with its reasoning, edits, and provider prompt cache intact. A successful landing ends silently, while a refusal can drive another fix in the same conversation.

The mechanism is not owned by the drain alone. It is spread across harness capabilities and session replay:

- Pi's [`land.ts`](../../tools/tillr-run/backends/pi/land.ts) validates and writes `landing-offer.json`, then returns `{ park: true }`. The Pi backend documentation says `parked-tool-calls` is the only required fork feature and that the [`mschulkind-oss/tillr-pi`](https://github.com/mschulkind-oss/tillr-pi) fork carries it because upstream Pi does not.
- The Pi adapter requires `pi --features` to report that feature, then closes the process with an unanswered call and later opens the saved session without a prompt. Its tool must distinguish a first offer, an idempotent re-park, and a staged answer.
- Claude Code has analogous behavior through an adapter-owned MCP server, a `PreToolUse` hook that defers the tool, a promptless `--resume`, and a `Stop` hook. The public tool name is currently `mcp__tillr__land`; the schema and the shared validation live in [`tools/tillr-run/claude/landing.go`](../../tools/tillr-run/claude/landing.go).
- [`ending_capability.go`](../../tools/tillr-run/run/ending_capability.go) recognizes `footer`, `call-suspends`, and `call-then-message`. The drain and brief generator branch on that adapter declaration.

This design keeps the semantic experience but deletes the fragile part: making the harness manufacture an unanswered call that a later process invocation must find, replay, and complete.

### 1.2 The fork and replay tax

`parked-tool-calls` is described as the sole Pi delta in the current backend documentation. That small fork footprint is still expensive because its consequences are not small:

1. **Distribution and verification.** Even after `1b393999` removed drain-side Pi building and rolling (`RollPi*` / `pi-build-agent-dir`), operators must still supply, pin, and probe a compatible patched Pi binary (`PI_HARNESS_BIN` or `PATH`) instead of running stock upstream Pi.
2. **Feature negotiation.** The backend refuses stock Pi unless `pi --features` reports the private capability. Test substitutes must emulate that capability too.
3. **Transcript lifecycle coupling.** A promptless `--session` replay depends on an unchanged active branch, an unanswered call, transcript retention, and no compaction or edit that moves the call out of the replay position.
4. **Cross-slot relocation.** Moving a retained session or transcript between agent slots exposes another layer of coupling: relocation requires harness-specific storage knowledge and can separate the replay path from the transcript path that produced the call.
5. **Backend asymmetry.** Pi and Claude Code each need bespoke suspension and replay behavior. Codex, Agy, and other stock harnesses cannot inherit the behavior merely by speaking MCP.
6. **Recovery ambiguity.** A process is expected to exit while the offer remains undecided, so a dead process, a parked transcript, a call-not-held fault, and a completed refusal are distinct states that operators and adapters must reconcile.

Promptless replay also spends complexity to recover cache locality after the process has already been stopped. The proposed design keeps the process and its live session present until the drain settles the call, which is the direct place where cache locality is needed.

### 1.3 Goal and non-goals

The goal is:

- run unmodified upstream Pi, Claude Code, Codex, and Agy binaries;
- require no fork-only tool protocol, transcript replay flag, or hook extension inside any harness;
- use only harness-supported MCP configuration plus stock lifecycle or tool hooks;
- preserve drain-owned serial landing, gate concurrency limits, independent post-gate review, refusal-in-session behavior, and exact offer identity;
- retain an explicit compatibility path while migration is in progress.

This design does not move policy, gate verdicts, judge ownership, squash landing, trunk proof, or post-gate review into the MCP process. It does not make MCP a parallel landing path, and it does not require a model turn to observe a successful settlement.

## 2. Preserved contract

`call-blocks` changes process lifetime, not landing semantics.

| Invariant | Owner under `call-blocks` |
| :--- | :--- |
| The offered change is the commit at `HEAD`, never dirty worktree state | Ending MCP tool |
| Immediate, fixable errors return in the live session as `isError: true` | Ending MCP tool |
| Only one ending call is open for a run | Ending MCP tool and durable handoff records |
| Gate admission, gate concurrency, judge execution, post-gate review, and serial land are controlled by the drain | `tillr-drain` |
| A gate, judge, or conflict refusal is returned to the original live session | Ending MCP tool, after the drain writes the answer |
| A landed or proven offer is never reopened for a model turn | `tillr-drain` and the terminal hook |
| Git is authoritative for commit content; durable JSON is only handoff state | All components read the commit, not a transcript copy |

The existing offer schema remains the worker-facing contract: `land` accepts the optional `left_undone`, `outside_work`, `flake_claims`, and `working_methods` fields; `obstacle` accepts its closed kind-specific fields; `no_change` keeps its current arguments; `surface_work` is the fourth blocking MCP tool alongside `land`, `obstacle`, and `no_change`, accepting its `mode: "continue"` or `mode: "block"` payload (`mode: "continue"` returns in-turn so the worker keeps working, while `mode: "block"` settles the run). MCP naming may render them as `mcp__tillr__land`, `mcp__tillr__obstacle`, `mcp__tillr__no_change`, and `mcp__tillr__surface_work`; the short schema name is the stable `tillr` API.

## 3. `call-blocks` moves suspension into the MCP tool

### 3.1 New ending capability

Add `call-blocks` as a fourth `ending-capability` value alongside `footer`, `call-suspends`, and `call-then-message`. It means:

1. The harness starts a standard MCP server process.
2. The ending tool publishes a valid offer before it blocks.
3. The harness process remains alive while the server waits.
4. The drain may settle the call without waiting for the harness to exit.
5. The ending tool eventually returns either an error result or a settled acknowledgement in that same invocation.

`call-blocks` is selected only after a backend's stock MCP and terminal-hook contract passes a startup probe. A backend that lacks the probe or hook stays on `call-suspends` or `footer`. Capability coexistence lets one drain run mixed backends during migration.

### 3.2 Fast local offer check

The MCP server reuses the existing shared validation and `offer-check` machinery before it writes the offer. `land` must reject, immediately and in-process:

- no commit to offer;
- dirty, staged, or untracked paths;
- a branch missing its authorized base;
- an already-refused commit that requires a new commit;
- a second open ending call;
- owed background-task wakes where that backend supports them;
- invalid `obstacle`, `no_change`, or `surface_work` fields (including the per-run `surface_work` call bound; mid-run `surface_work` still does not require a clean worktree or a commit above base);
- any declared fast offer check that reports `fail`.

A local rejection is a normal MCP error result with `isError: true`. It never writes `landing-offer.json`, never starts the post-offer `call-blocks` blocking pause (a live `tillr-run offer-check` subprocess independently pauses outer wall and silence timers while `offer-check-active.json` is fresh per [offer-check outer-wall pause](./offer-check-outer-wall-pause.md)), and lets the model fix the problem in the current turn. `unknown` offer-check outcomes retain the existing policy: record them and pass the offer to the authoritative gate rather than treating infrastructure uncertainty as a worker refusal.

### 3.3 Offer publication and blocking wait

After validation, the MCP server atomically writes `landing-offer.json` with the same existing identity, base, commit, tool, transcript metadata where available, and optional structured fields. Standard MCP `tools/call` carries no harness `tool_use_id` (Claude Code's `_meta["claudecode/toolUseId"]` is harness-specific), so the MCP server uses a harness-supplied call identifier when present and mints a fresh `call_id` when the harness does not supply one. It then blocks the MCP request on a local filesystem wait, not a model request and not a new `tillr-run` process. The write has one owner: the MCP ending server. The drain never rewrites the offer.

A single live `run_id` may publish sequential offers `C1 -> C2` without exiting (for example, after a `surface_work` answer or a gate refusal on `C1`, the worker continues in-turn and later calls `C2`). Under [`D-BMLT6`](#D-BMLT6) (designer's decision, already built in slices 1–6; the owner may overturn this), success settlement uses a dedicated `landing-settled.json` handoff file carrying `{"call_id": "<id>", "text": "Landing settled."}` (written by `writeLandingSettlement` via `landingSettlement` in [`tools/tillr-drain/drain/landing_call.go`](../../tools/tillr-drain/drain/landing_call.go)) rather than overloading `landing-answer.json`, so offer, refusal/`surface_work` answer, and success settlement remain mechanically distinct while `call-suspends` coexists; authoritative outcome and settled commit identity live in the drain store (`call.*` and `landings` events) and Git rather than in the handoff file. The wait therefore recognizes only terminal records bound to the active `call_id`:

| Durable record | Writer | Meaning to the blocked call |
| :--- | :--- | :--- |
| `landing-answer.json` | `tillr-drain` | Return `text` with `isError: kind !== "surfaced"` (`isError: false` for `surface_work` answers with `kind: "surfaced"`, `isError: true` for refusals) and allow the session to continue |
| `landing-settled.json` | `tillr-drain` | Return a short success acknowledgement (`isError: false`) and mark the session terminal |

Preserving `isError: kind !== "surfaced"` keeps `surface_work` working in-turn when `kind: "surfaced"` is returned, so retiring `parked-tool-calls` does not break `surface_work`. The server rejects missing, malformed, stale, or different-call terminal records rather than consuming them. It uses bounded in-process polling with a short local interval, because this is one request per worker and cross-platform filesystem notifications are not a portable contract.

### 3.4 Drain ownership while the harness is alive

`tillr-drain` currently receives a suspended ending when the harness process exits. Under `call-blocks`, offer intake instead treats the live offer as terminal input for the run attempt whenever `landing-offer.json.call_id` has no matching `call_id` in `landing-answer.json` or `landing-settled.json` (or in per-call files keyed by `call_id`). Because a single live `run_id` may publish sequential offers `C1 -> C2` without exiting, intake must key on `call_id` rather than mere file existence so an earlier `landing-answer.json` for `C1` never hides or satisfies `C2`. The drain detects `landing-offer.json` for a staged `call-blocks` run, records the call, and continues its normal gate, judge, review, and landing pipeline while the tool process waits.

This does not free a drain worker slot before settlement. It changes what the slot is doing: the harness remains the lease holder, while the gate and judges use their existing independent capacities. Serial landing and the green-trunk rules remain on the drain's existing path, including item, gate, and trunk concurrency caps.

Independent post-gate review is still outside the original worker context. A pass on offer checks is only an input to candidate intake, not a bypass of the gate or review.

### 3.5 Refusal delivery in the live session

On synchronous gate, judge, fence, conflict, or design refusal (or `surface_work` settlement/refusal), the drain atomically writes `landing-answer.json` containing the existing immutable answer text, `kind`, and the matching `call_id`. The waiting MCP call observes the matching `call_id` and returns:

```json
{
  "content": [{"type": "text", "text": "ANSWER: gate ..."}],
  "isError": true
}
```

(For `surface_work` with `kind: "surfaced"`, `isError` is `false` per `isError: kind !== "surfaced"`.)

Because the call never completed before this result, the harness attaches the response to the original live tool call. The model receives the result on its next turn without process restart, session lookup, transcript replay, or branch relocation. Prompt-cache state remains attached to the live process and provider session for its normal lifetime.

A single live `run_id` may therefore publish sequential offers `C1 -> C2` without exiting: the worker fixes and commits a new candidate and calls the tool again, with the MCP server minting a fresh `call_id` (unless the harness supplies a new tool-call ID) for `C2`. The same `call_id` can be redelivered after an MCP transport glitch, but the drain records one immutable answer and the server must return identical text for that call. Under the 2026-12-22 owner rulings removing automatic post-gate trunk revert and inline historical bisection ([Landing principles](./landing-principles.md#17-disable-a-flaky-check-file-its-repair-and-count-it-neither-green-nor-blocking) and [Section 3.1 of the operating rulings](../reference/operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable), `99bc99fb`, `b1172a41`, implemented in `cad62056`), post-merge regressions route to targeted fix-forward repair items at `HEAD` or flake quarantine rather than reopening a `landed` worker's call; if an explicit operator/mechanic-gated or historical post-settlement answer is ever staged after `landing-settled.json` has exited the live harness, it uses [Section 4.2](#42-harness-or-container-relaunch-during-gate)'s normal-prompt recovery path.

### 3.6 Success settlement and clean exit

After the drain has accepted the landing path at `landed` (when the fast-gate merge lands on trunk) or closed `no_change` (or `surface_work(mode="block")`), it atomically writes `landing-settled.json` with `call_id` and `text: "Landing settled."` (`landingSettlement` / `writeLandingSettlement` in [`tools/tillr-drain/drain/landing_call.go`](../../tools/tillr-drain/drain/landing_call.go)); authoritative outcome and settled commit identity remain in the drain store (`call.landed`, `call.closed`, and `landings` events) and Git, not in the handoff file. Writing `landing-settled.json` at `landed` lets the live harness exit immediately without waiting for asynchronous heavy trunk proof (`proven`); under the 2026-12-22 rulings removing automatic post-gate trunk revert and inline bisection (`99bc99fb`, `b1172a41`), post-merge regressions route to targeted fix-forward repair items at `HEAD` or flake quarantine rather than waking the settled worker session. The waiting MCP server returns the fixed `"Landing settled."` acknowledgement with `isError: false`.

A stock harness post-tool hook watches for the matching settlement. Once the acknowledgement is present, it exits or stops the session before the harness requests another model turn. A `Stop` hook is the portable fallback for harnesses that invoke model-turn hooks only after the stop decision. The hook itself does no gate work and does not decide that a landing passed; it observes the drain-owned record.

As a safety net, the drain sends `SIGTERM` to its owned harness process after it observes `landing-settled.json` and gives the hook a short grace period. The process is still a drain child tracked by the existing run environment. This termination is idempotent and is not used as the normal landing mechanism. The drain records `settled`, `hook-exited`, or `term-required` distinctly for diagnosis.

The hook must not terminate on `landing-offer.json`, on a local error, or on `landing-answer.json`. Doing so would hide a refusal that should be repaired in-turn.

```mermaid
sequenceDiagram
    participant M as Model
    participant H as Stock harness
    participant T as Tillr MCP tool
    participant D as Tillr drain
    participant G as Gate and review
    M->>H: land(call C)
    H->>T: MCP tools/call C
    T->>T: local validation and offer-check
    alt local refusal
        T-->>H: isError tool_result
        H-->>M: same live turn continues
    else valid offer
        T->>D: atomic landing-offer.json(C, HEAD)
        Note over T,H: Tool call blocks and session stays live
        D->>G: gate, judge, post-gate review
        alt refusal
            D->>T: atomic landing-answer.json(C)
            T-->>H: refusal isError tool_result
            H-->>M: same live session continues
        else accepted
            D->>T: atomic landing-settled.json(C)
            T-->>H: short settled acknowledgement
            H->>H: post-tool or Stop hook exits
            opt hook did not exit
                D->>H: SIGTERM after grace period
            end
        end
    end
```

### 3.7 Pure decision and effectful shell

The pure decision is `settleEndingCall(offer, gate verdicts, judge verdicts, review state, trunk state) -> {answer | settled | wait}`. It does not touch files or processes. The effectful drain shell owns call events and writes exactly one terminal record for that call. The MCP server owns the offer and returns the corresponding MCP result. The hook owns only session exit.

No component may infer a pass from a process exit. Under `call-blocks`, an exit with an offer and no terminal record is an interrupted block, not a successful landing.

## 4. Recovery and timeout state machine

### 4.1 Tool timeout is not gate cancellation

Each harness must configure the ending MCP request timeout above the largest supported gate and review budget. The MCP server should advertise that it is intentionally long-running; the harness timeout remains a transport ceiling, not a landing deadline.

A timeout that fires while the drain still owns the offer must become a machinery hold, not an implicit refusal and not a permit to submit a duplicate offer. The server or adapter records `ending-call-transport-timeout` with the `call_id`. The drain can continue settling the Git outcome. If the drain later refuses, the run resumes with the answer as a normal user prompt because the exact blocked call is no longer live.

The only retryable unit is terminal-file observation. The MCP tool never reruns the gate, never submits a second offer with the same commit, and never releases landing concurrency.

### 4.2 Harness or container relaunch during gate

Commit state survives separately from process state. Recovery is therefore keyed by the offer's `call_id` and commit, not by a transcript path:

1. If the container or harness dies after `landing-offer.json` but before settlement, the drain continues using the committed tree and pinned branch.
2. If the gate lands the commit (`landed`) or closes `no_change`, the drain writes or preserves `landing-settled.json`; no worker session is kept open waiting for asynchronous heavy trunk proof (`proven`).
3. If the gate, judge, review, or conflict refuses synchronously, the drain records `landing-answer.json`. A still-live MCP request receives it as the call result. A dead session is relaunched with a normal prompt containing that answer and the branch state. Automatic post-gate trunk revert and inline historical bisection were removed on 2026-12-22 (`99bc99fb`, `b1172a41`, `cad62056`: post-merge regressions now route to targeted fix-forward repair items at `HEAD` or flake quarantine instead of waking the settled worker), and any explicit operator/mechanic-gated or historical post-settlement answer still uses this normal-prompt recovery path with the answer and branch state.
4. Reconciliation refuses to launch a promptless replay. It either joins the still-live call or starts the documented normal-prompt fallback; it never searches another slot's transcript for an unanswered call.
5. A later process must not recreate `landing-offer.json` for an already-answered call. It reconciles the existing call first.

The prompt fallback is a deliberate cache miss. It is used only after the live transport was lost, so it does not reintroduce normal path transcript relocation bugs.

### 4.3 Drain crash

If `tillr-drain` dies, the MCP wait remains bounded by the configured timeout. On restart, the drain reconciles open `call-blocks` offers from durable state and resumes the existing idempotent gate and landing lifecycle. It does not require the harness to resubmit. If the tool timeout fires first, the normal-prompt recovery path carries the eventual answer when the drain returns.

### 4.4 No duplicate turns or calls

A `Stop` or post-tool hook must be side-effect free except for exit. It must be idempotent if invoked twice. The run wrapper treats the drain-owned settlement marker as the terminal acknowledgement and does not emit a keep-going nudge for a settled call. Multiple tool calls in one assistant message are rejected before publication, as they are today, because only one ending call may own the run's terminal state.

## 5. Trade-offs and mitigations

### 5.1 Idle memory

A blocked tool keeps the harness, MCP server, and possibly provider runtime alive. A reasonable planning range is roughly 100 to 150 MB per idle harness process, depending on backend. `git-lean`'s lane count remains the controlling bound; no automatic process-count increase is part of this design.

Mitigation is not to move the gate into the harness. Keep memory bounded by existing ordinary and express lane caps, report blocked-call memory and age, and use `SIGKILL` only as the existing evacuation path after an item has a durable committed offer and recoverable branch. The operator may choose fewer concurrent lanes if the memory trade is larger than the replay tax.

### 5.2 Worker timers

Wall-clock or idle-stall timers normally detect a worker that has stopped doing useful work. Waiting in an ending call is useful, and gate latency is not worker latency. While `landing-offer.json` exists for a `call-blocks` run and `landing-offer.json.call_id` has no matching `call_id` in `landing-answer.json` or `landing-settled.json` (or in per-call files keyed by `call_id`), the run wrapper pauses:

- worker wall time;
- idle stall and no-output checks;
- repeated-ending or keep-going nudges.

It does not pause safety ceilings around the drain, gate, judge, `offerCheckGateTimeout` (30 minutes), `OfferCheckStaleAfter` (60 seconds), or MCP tool call. On `HEAD`, `pauseableWall` is generalized across ending capabilities so `tillr-run exec` holds both `monitor.wall` and `monitor.silence` paused whenever `blockingPaused || offerCheckPaused` holds ([offer-check outer-wall pause](./offer-check-outer-wall-pause.md), [`tools/tillr-run/run/offer_check_pause.go`](../../tools/tillr-run/run/offer_check_pause.go)). The `call-blocks` post-offer pause (`blockingPaused`) still starts only after the atomic `landing-offer.json` write succeeds and stops as soon as the active `call_id` receives its answer or settlement, so sequential offers `C1 -> C2` inside one live `run_id` pause and resume cleanly per call. A malformed or local offer failure never starts `blockingPaused` and remains an ordinary active worker turn.

### 5.3 Tool-call timeout policy (`D-BMLT7`)

*Designer's decision (withdrawn from [`OQ-BMLT2`](#OQ-BMLT2) under [Section 2.2a of the operating rulings](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); the owner may overturn this).*

The stock harness controls transport timeouts, while [Section 0.4 of the operating rulings](../reference/operating-rulings.md#04-no-arbitrary-short-timeouts) forbids arbitrary short timeouts (requiring worker walls of at least 45 minutes) and bounded fault recovery forbids disabling timeouts altogether (which would leave an immortal idle process if the drain dies). Therefore, each `call-blocks` adapter derives a finite MCP call timeout as:

- `max(45 minutes, configured fast-gate budget + independent review budget + 5-minute settlement margin)`.

The adapter records the derived value and fails preflight if the harness's configured transport ceiling is shorter than this envelope. If the derived timeout expires after `landing-offer.json` is published, the adapter or MCP server records `ending-call-transport-timeout` and routes recovery to [Section 4](#4-recovery-and-timeout-state-machine)'s durable offer recovery path — never to a second offer or an implicit refusal. On `91e69daa`, `AwaitLandingResponse` ([`tools/tillr-run/claude/blocking_landing.go`](../../tools/tillr-run/claude/blocking_landing.go)) still inherits its caller context without enforcing this derived envelope and needs this check before default activation.

### 5.4 Prompt-cache and provider lifetime

Blocking preserves the best-case cache and transcript identity: nothing resumes, branches, or relocates. The process does pay for idle memory and may hold provider session resources, but it avoids a cold model request on success and avoids the current promptless replay implementation on refusal. If a container interruption kills the session, the normal-prompt fallback is the intentionally exceptional path.

### 5.5 Synergy with `git-lean`

The shipped [`git-lean`](../../config/tillr/charters/git-lean/README.md) charter is a good proving ground because it has one worker and optional judge, a bounded gate, and no multi-stage ceremony or post-gate loop. `call-blocks` lets that charter keep one simple stock-harness process alive through its one meaningful offer decision. The design is not limited to `git-lean`; that charter only narrows the first rollout failure surface.

Pairing the feature with a strictly bounded fast gate is important. A slow or unbounded gate turns memory locality into memory retention. `git-lean` already tells operators to keep the fast gate inside a lane-affordable budget.

## 6. Harness compatibility

No upstream backend source is patched. The actual backend set in `tools/tillr-run/backends/` is `agy`, `claude`, `command`, `muse`, `native`, and `pi`: `native` already implements `call-suspends` in-process in Go without MCP or a fork, `command` and `muse` use `footer`, and there is no `codex` adapter in the tree yet. The compatibility unit for MCP-capable stock harnesses is generated configuration plus a small `tillr-run` MCP server and hook command:

| Harness | MCP transport | Exit mechanism | Required stock property |
| :--- | :--- | :--- | :--- |
| Pi (`pi`) | stdio MCP | post-tool hook or Stop hook | ordinary MCP tools may remain in-flight; a hook can terminate after settlement |
| Claude Code (`claude`) | stdio MCP | current stock `PostToolUse` or `Stop` configuration | hooks can distinguish a settled terminal call from a refusal |
| Agy (`agy`) | stdio MCP | stock post-tool or stop lifecycle hook | ending call result stays attached to the active invocation |
| Codex (no adapter in `tools/tillr-run/backends/` yet) | stdio MCP | stock post-tool or stop lifecycle hook | MCP invocation survives the configured call timeout |

For a backend whose stock release cannot terminate from the post-tool event, the Stop hook plus the drain `SIGTERM` safety net is the compatibility contract. The model turn must still not run before termination; if a stock harness always starts a model turn before a usable stop event, it cannot claim `call-blocks` and must remain on another capability.

**Startup capability probe (`D-BMLT8`, designer's decision withdrawn from [`OQ-BMLT3`](#OQ-BMLT3) under [Section 2.2a of the operating rulings](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); the owner may overturn this).** Guided by [Section 3.5 of the operating rulings](../reference/operating-rulings.md#35-fake-driven-testing-and-native-backend-boundaries) (fake-driven verification) and no-silent-fallbacks (rejecting static version allowlists that drift on upstream releases and rejecting unverified implicit selection), advertising `call-blocks` for a stock harness requires a deterministic local no-model startup probe against the installed binary. The probe runs a local fixture that blocks one MCP ending call, emits a simulated `landing-settled.json`, exercises the configured post-tool or `Stop` hook, verifies that the process exits with zero extra model turn, and checks the configured call-timeout envelope (`D-BMLT7`). When the installed binary fails the probe, the drain keeps that backend on its fallback capability (`call-suspends` or `footer`). On `91e69daa`, `recordEndingCapabilities` ([`tools/tillr-drain/drain/landing_call.go`](../../tools/tillr-drain/drain/landing_call.go)) does not yet run this probe.

Agy and Codex adapters may generate their own standard configuration syntax, but that is tillr adapter code, not a modification to either harness. The same MCP JSON-RPC messages and terminal records cross every adapter.

## 7. Migration and rollout

### 7.1 Coexistence

Ship `call-blocks` beside `call-suspends` under an explicit capability declaration. The existing landing answer, call event, branch, and gate records remain valid. No mixed-mode transcript translation is needed: each run declares one ending behavior when staged.

The first implementation must support a drain with:

- `call-blocks` runs that write and observe `landing-settled.json`;
- `call-suspends` Pi or Claude runs that still use promptless replay;
- `footer` runs as the fallback;
- one capability chosen per staged run, never changed mid-run.

### 7.2 Proving sequence

1. **Contract tests.** A scripted MCP client calls `land`, verifies immediate errors before offer publication, then observes the drain-style answer or settlement and the exact MCP `isError` value.
2. **Drain tests.** Keep the harness process alive while gate, judge, serial landing caps, and independent post-gate review run. Assert that a refusal returns to the same session and a pass writes settlement without another model turn.
3. **Recovery tests.** Kill the harness after the offer; continue landing on pass and resume by normal prompt on refusal. Kill and restart the drain while a call is blocked and reconcile the same `call_id`.
4. **`git-lean` end to end.** Run both `single-worker@v1` and a judge-enabled workflow with stock Pi and stock Claude Code, with the gate configured to cover immediate checks and full candidate intake.
5. **Portability matrix.** Run the same fixture on Codex and Agy, proving the MCP timeout, no-extra-turn hook, and normal-prompt relaunch behavior.
6. **Load check.** Hold several ending calls through representative gates and record RSS, timeout margin, and slot occupancy.

The acceptance result is binary: every tested stock backend lands and refuses without a harness source patch, private feature flag, promptless replay, or additional model turn after a successful settlement.

### 7.3 Retirement

After stock Pi and stock Claude Code pass the `git-lean` matrix, make `call-blocks` the default capability for those adapters. Keep `call-suspends` available for one migration window so existing retained calls can settle or be explicitly recovered.

Then remove the Pi `parked-tool-calls` requirement from `pi --features` gating and retire replay-only resume paths when no retained `call-suspends` calls can need them (commit `1b393999` already removed the private Pi roll dependency `RollPi*` / `pi-build-agent-dir`, and `bd2ffa38` removed the separate `bin/pi-forks` fork-delivery subsystem). Because the blocking MCP server includes `surface_work` and preserves `isError: kind !== "surfaced"`, `parked-tool-calls` can retire without breaking `surface_work`. The patched-Pi requirement can be removed from adapter gating only after replay retention and in-flight runs are reconciled.

As verified on 2026-12-22 (`91e69daa`), moving Pi from opt-in `call-blocks` to default-on and deleting `parked-tool-calls` spans more than `tools/tillr-run/backends/pi/`:

- [`tools/tillr-run/backends/pi/ending-capability`](../../tools/tillr-run/backends/pi/ending-capability) currently declares `footer`, and `recordEndingCapabilities` in [`tools/tillr-drain/drain/landing_call.go`](../../tools/tillr-drain/drain/landing_call.go) overrides it for Pi by calling `probePiEndingCapability` (`probePiEndingCapabilityWithTiming`), which probes `pi --features` for `parked-tool-calls` and returns only `call-suspends` or `footer`.
- [`tools/tillr-run/backends/pi/pi-harness.sh`](../../tools/tillr-run/backends/pi/pi-harness.sh) sets `PI_REQUIRED_FEATURES="parked-tool-calls"` and runs `pi --features` (and `--version`) unless `TILLR_ENDING_CAPABILITY=call-blocks`, `TILLR_CALL_BLOCKS=1`, or `TILLR_PI_FEATURES` is set.
- [`tools/tillr-run/backends/pi/run-pi`](../../tools/tillr-run/backends/pi/run-pi) selects `call-blocks` only when `TILLR_CALL_BLOCKS=1` or staged `ending-capability` holds `call-blocks`, otherwise exports `TILLR_CALL_SUSPENDS=1` for `call-suspends` and invokes `tillr-run pi-landing-call-held` ([`tools/tillr-run/pihelper/landing_call_held.go`](../../tools/tillr-run/pihelper/landing_call_held.go)) for promptless `--session` replay. Under `call-blocks`, `awaitEndingCall` in [`tools/tillr-run/backends/pi/ending-call.ts`](../../tools/tillr-run/backends/pi/ending-call.ts) polls `landing-answer.json` and `landing-settled.json` directly.
- `run-pi` passes 18 distinct Pi CLI flags (`--print`, `--mode`, `--model`, `--thinking`, `--no-session`, `--no-tools`, `--no-skills`, `--no-context-files`, `--no-prompt-templates`, `--no-mcp`, `--no-extensions`, `-e`, `--session`, `--session-id`, `--subagents-model-settings`, `--exclude-tools`, `--skill`, `--append-system-prompt`). Neither `tools/tillr-run/backends/pi/` nor the reference or roadmap docs define a retired trio of fork-only flags (`rg -n 'three legacy|fork-only flag' tools/tillr-run/backends/pi docs/reference docs/tillr` on 2026-12-20 returned no matches).
- `PiDialect` in [`tools/tillr-run/extract/dialects.go`](../../tools/tillr-run/extract/dialects.go) and `usageFields` / `Details` in [`tools/tillr-run/extract/usage.go`](../../tools/tillr-run/extract/usage.go) parse `turn_end` `message.usage` (`totalTokens`, `input`, `output`, `cacheRead`, `cacheWrite`, `reasoning`, and `cost.total`), outside `tools/tillr-run/backends/pi/`.
- [`OQ-NAB3`](./tillr-native-agent-backend.md#OQ-NAB3) (owner ruling, 2026-11-27) states verbatim: *"I want to keep the pi backend, at least for now. Long time till we get rid of that."* Although `1b393999` already removed `RollPi*` and `pi-build-agent-dir`, that ledger row still names `mschulkind-oss/tillr-pi` alongside `backends/pi/` until superseded.

Settling which flags to remove and whether to keep or waive the staged coexistence sequence is tracked in [`OQ-BMLT4`](#OQ-BMLT4) and [`OQ-BMLT5`](#OQ-BMLT5).

Codex and Agy become eligible as defaults when their probe passes. A backend with a stock-release regression falls back by capability selection for new runs; it does not receive a fork as the repair.

## 8. Observability and what done looks like

The run record must make the new wait visible without parsing transcripts:

- `call-blocked` with `run_id`, `call_id`, `commit`, and blocked timestamp;
- `call-answer-ready` when `landing-answer.json` is observed;
- `call-settled` when `landing-settled.json` is observed;
- `hook-exit`, `term-required`, or `transport-timeout` with bounded detail;
- blocked wall duration separate from worker active duration;
- current MCP wait count and aggregate RSS estimate for blocked harnesses.

Done means an operator can inspect a run and answer all of these without opening the harness transcript:

1. Was a valid offer published?
2. Is the live MCP call still waiting, or did the transport disappear?
3. Did the drain answer, settle, or only hold?
4. Did the stock hook exit without another model turn?
5. If relaunch was needed, was recovery performed by a normal prompt with the same committed branch?

## 9. Open Questions

1. <a id="OQ-EMS1"></a>💬 **OQ-EMS1: Should worker ending-call ingestion revise `D-WM3` and the `flake_claims` cap from synchronous rejection to normalization/truncation?**

   <!-- vantage: question id=OQ-EMS1 leaning="Option A - revise worker ending-call ingestion across Pi, Claude MCP, and Native to normalize and UTF-8-truncate non-critical working_methods fields and cap working_methods and flake_claims lists at 3 entries while running forbidden-token hygiene checks before truncation and keeping tracked ValidateEntry strict." -->

   Raised 2026-12-20 by [Land metadata limits, obstacle tool schemas, partial spend on reclaimed runs, and request split scope](./ending-metadata-and-partial-spend.md#1-clause-1a---land-and-no_change-metadata-limits-working_methods-flake_claims). Today [`D-WM3`](../reference/tillr-working-methods.md#D-WM3) (a designer's decision from an operator request, 2026-11-30; enforced in [`tools/tillr-run/run/working_methods.go`](../../tools/tillr-run/run/working_methods.go), [`tools/tillr-run/backends/pi/working_methods.ts`](../../tools/tillr-run/backends/pi/working_methods.ts), [`tools/tillr-run/claude/landing.go`](../../tools/tillr-run/claude/landing.go), and [`tools/tillr-run/native/ending.go`](../../tools/tillr-run/native/ending.go)) synchronously rejects `land` and `no_change` offers when `working_methods` fields exceed byte/count limits, and [Section 2.1 of the landing call reference](../reference/tillr-landing-call.md#21-the-land-call) (`validateFlakeClaims` in [`land.ts`](../../tools/tillr-run/backends/pi/land.ts) and `validateFlakeClaimsList` in [`claude/landing.go`](../../tools/tillr-run/claude/landing.go)) synchronously rejects `land` offers when `flake_claims` exceeds 3 entries (`flake_claims` is `land`-only, not a `no_change` field). This leaves a product/policy trade-off between silent truncation of non-critical worker metadata (saving worker turns when valid code is ready) and strict synchronous rejection (keeping metadata bounds explicit without silent truncation):

   - **Option A (recommended). Revise worker ending-call ingestion from rejection to normalization/truncation.** Normalize and UTF-8-truncate over-limit `working_methods` text fields (`summary`, `commands`, `symptom`, `recipe`, `retire_when`), cap list lengths (`working_methods` at 3 on `land`/`no_change`, `commands` at 8, `paths` at 16, `flake_claims` at 3 on `land`) per [Section 1.2 of the draft design](./ending-metadata-and-partial-spend.md#12-candidate-normalization-contract-if-oq-ems1-selects-option-a), run forbidden-token hygiene checks **before** truncation, keep structural/identity errors (`method_key`, unknown keys, duplicate keys, missing required `flake_claims` `selector`/`evidence`) synchronously rejected, and keep tracked `ValidateEntry` ([`tools/tillr-item/item/working_methods.go`](../../tools/tillr-item/item/working_methods.go)) strict. Update `D-WM3` and `docs/reference/tillr-landing-call.md` when built.
   - **Option B. Keep `D-WM3` and the 3-entry `flake_claims` cap as strict synchronous rejections.** Leave runtime rejection unchanged on `land` and `no_change`, and only advertise the byte/count bounds more prominently in the ending-tool JSON schema descriptions.

   _Leaning:_ Option A. Normalizing non-critical metadata bounds prevents valid work from failing its ending call while preserving pre-truncation hygiene checks, strict tracked-file validation, and consistent rules across Pi, Claude MCP, and Native.

   **Answer:**
   > _(empty; fill in when decided)_

2. <a id="OQ-BMLT4"></a>💬 **OQ-BMLT4: Which Pi fork or migration flags should be dropped on the Pi fork-removal path?**

   <!-- vantage: question id=OQ-BMLT4 leaning="Option A - verify against stock upstream Pi first and drop only flags that stock upstream Pi rejects, plus pi --features and Pi-only migration env vars when parked-tool-calls retires." -->

   A filed Pi fork-removal request asks to remove *"the three legacy fork-only flags"* (and its criterion names *"the three legacy Pi fork CLI flags"*), but neither `tools/tillr-run/backends/pi/` nor the reference or roadmap docs define a three-flag set (`rg -n 'three legacy|fork-only flag' tools/tillr-run/backends/pi docs/reference docs/tillr` on 2026-12-20 returned no matches). Verified on 2026-12-22 (`91e69daa`): [`pi-harness.sh`](../../tools/tillr-run/backends/pi/pi-harness.sh) checks only one fork feature (`PI_REQUIRED_FEATURES="parked-tool-calls"` via `pi --features`), while [`run-pi`](../../tools/tillr-run/backends/pi/run-pi) passes 18 distinct Pi CLI flags — including `--no-context-files`, `--no-mcp`, `--exclude-tools`, `--session-id`, and the extension-registered `--subagents-model-settings`, each enforcing active trim, probe isolation, design-seat tool stripping, cold-session creation, or subagent policy scoping — and reads three migration environment variables (`TILLR_CALL_BLOCKS`, `TILLR_CALL_SUSPENDS`, and `TILLR_PI_FEATURES`, with `TILLR_CALL_BLOCKS` also read by [`tools/tillr-run/backends/claude/run-claude`](../../tools/tillr-run/backends/claude/run-claude)). A worker cannot guess which flags to delete without risking silent breakage of isolation or Claude compatibility.

   - **Option A. Verify against stock upstream Pi first, then drop only unsupported CLI flags and retire `pi --features` with `parked-tool-calls`.** Run a verification pass against an unmodified stock upstream Pi binary to identify which CLI flags (if any) upstream Pi rejects and to confirm its `turn_end` usage schema; drop only those verified flags (replacing any lost isolation in adapter code) and retire `pi --features`, `TILLR_CALL_SUSPENDS`, and `TILLR_PI_FEATURES` when [`OQ-BMLT5`](#OQ-BMLT5) retires `parked-tool-calls`.
   - **Option B. Name the exact three Pi CLI flags in this ruling and drop them from `run-pi` / `pi-harness.sh` directly.** Specify the exact three CLI flags to remove (and accept the resulting change in startup trim, tool exclusion, probe flags, or session flags) without waiting for an upstream binary audit.
   - **Option C. Drop the three adapter migration environment variables (`TILLR_CALL_BLOCKS` on Pi, `TILLR_CALL_SUSPENDS`, `TILLR_PI_FEATURES`) and leave Pi CLI flags unchanged except `pi --features`.** Retire the three environment toggles in `tools/tillr-run/backends/pi/` once Pi uses `call-blocks` unconditionally (keeping `TILLR_CALL_BLOCKS` in `tools/tillr-run/backends/claude/run-claude` until Claude also defaults on).

   _Leaning:_ Option A. Audit against stock upstream Pi first so no active confinement or subagent-policy CLI flag is removed on speculation, and remove `pi --features`, `TILLR_CALL_SUSPENDS`, and `TILLR_PI_FEATURES` alongside `parked-tool-calls` retirement under [`OQ-BMLT5`](#OQ-BMLT5).

   **Answer:**
   > _(empty; fill in when decided)_

3. <a id="OQ-BMLT5"></a>💬 **OQ-BMLT5: Should Pi default `call-blocks` on and delete `parked-tool-calls` immediately, or follow the staged `git-lean` proof and coexistence window?**

   <!-- vantage: question id=OQ-BMLT5 leaning="Option A - follow Section 7.2 and Section 7.3 in three slices: verify stock upstream Pi turn_end usage and git-lean matrix first, default Pi to call-blocks across tillr-run and tillr-drain with one coexistence window, then delete parked-tool-calls and pi-landing-call-held." -->

   [Section 7.3](#73-retirement) gates defaulting `call-blocks` on behind stock Pi and stock Claude Code passing the `git-lean` matrix ([Section 7.2](#72-proving-sequence)) and keeps `call-suspends` for one migration window before deleting `parked-tool-calls` gating and promptless replay. In addition, [`OQ-NAB3`](./tillr-native-agent-backend.md#OQ-NAB3) (owner ruling, 2026-11-27: *"I want to keep the pi backend, at least for now. Long time till we get rid of that."*) currently records `mschulkind-oss/tillr-pi` staying alongside `backends/pi/` (even though `1b393999` already removed `RollPi*` and `pi-build-agent-dir`). Defaulting Pi to `call-blocks` also requires changing `recordEndingCapabilities` / `probePiEndingCapability` in [`tools/tillr-drain/drain/landing_call.go`](../../tools/tillr-drain/drain/landing_call.go) (outside `tools/tillr-run/backends/pi/`), and verifying `turn_end` usage lives in [`tools/tillr-run/extract/dialects.go`](../../tools/tillr-run/extract/dialects.go) and [`tools/tillr-run/extract/usage.go`](../../tools/tillr-run/extract/usage.go).

   - **Option A. Keep the staged retirement sequence ([Section 7.2](#72-proving-sequence) and [Section 7.3](#73-retirement)) in three sequential slices.** First verify stock upstream Pi `turn_end` usage parsing in `tools/tillr-run/extract/` and pass the `git-lean` matrix with opt-in `call-blocks`; next default Pi to `call-blocks` across `tools/tillr-run/backends/pi/` and `tools/tillr-drain/drain/landing_call.go` while keeping `call-suspends` for one coexistence window; finally delete `parked-tool-calls`, `pi --features` gating, and `pi-landing-call-held`, clarifying that `backends/pi/` stays supported under [`OQ-NAB3`](./tillr-native-agent-backend.md#OQ-NAB3) on stock upstream Pi while retiring the `mschulkind-oss/tillr-pi` fork dependency.
   - **Option B. Waive the `git-lean` matrix and coexistence window for Pi and cut over in one change.** Waive [Section 7.3](#73-retirement)'s proving and coexistence gates for Pi (accepting that any remaining retained `call-suspends` Pi sessions fall back to normal-prompt recovery), clarify that [`OQ-NAB3`](./tillr-native-agent-backend.md#OQ-NAB3) retains `backends/pi/` on stock upstream Pi without the fork, expand build scope to include `tools/tillr-drain/drain/landing_call.go` and `tools/tillr-run/extract/`, default Pi to `call-blocks`, and delete `parked-tool-calls` and `pi-landing-call-held` immediately.
   - **Option C. Keep `call-blocks` opt-in on Pi until the startup probe ([`D-BMLT8`](#D-BMLT8)) and derived timeout envelope ([`D-BMLT7`](#D-BMLT7)) are built and verified for both Pi and Claude Code.** Defer both the default flip and `parked-tool-calls` removal, and allow only the independent `turn_end` usage verification in `tools/tillr-run/extract/` to proceed now.

   _Leaning:_ Option A. Prove stock upstream Pi on `git-lean` and verify `turn_end` usage first, then flip the default across `tillr-run` and `tillr-drain` with one migration window before deleting `parked-tool-calls` and `pi-landing-call-held`.

   **Answer:**
   > _(empty; fill in when decided)_

## 10. Acceptance criteria

Opt-in slices 1–6 have landed on `main` ([Implementation status](#implementation-status)). Default activation, Pi fork retirement, and worker ending-call metadata ingestion are ready to finalize once [`OQ-EMS1`](#OQ-EMS1), [`OQ-BMLT4`](#OQ-BMLT4), and [`OQ-BMLT5`](#OQ-BMLT5) are ruled and an implementation plan proves these observable outcomes:

1. Stock Pi can run a `git-lean` item through `call-blocks` without `parked-tool-calls`, a Pi fork, or a promptless `--session` call.
2. Stock Claude Code can run the same item through the standard MCP server and stock hooks without `PreToolUse` deferral or promptless `--resume`.
3. Stock Codex and Agy pass the same no-extra-turn, refusal-in-session, and recovery probe before receiving the capability.
4. A failing local offer check returns `isError: true` before `landing-offer.json` exists.
5. A gate or judge refusal returns as the original MCP call result in the same live harness session.
6. A successful settlement exits through the hook, with drain `SIGTERM` observed only as a fault-path safety net.
7. The worker wall and idle timers do not charge the blocked MCP interval; the drain gate and tool timeout ceilings remain active.
8. Killing the harness after offer publication does not lose a committed pass or refusal: the drain finishes the landing or relaunches with a normal prompt.
9. Gate concurrency caps, serial squash landing, and independent post-gate review are unchanged.
10. A migration drain can run `call-blocks`, `call-suspends`, and `footer` nodes concurrently without mixing their terminal-file behavior.

## Decision Ledger

No owner ruling is settled in this document. `D-BMLT1` through `D-BMLT8` are designer's decisions that the owner may overturn; [`OQ-BMLT1`](#OQ-BMLT1) through [`OQ-BMLT3`](#OQ-BMLT3) were withdrawn under [Section 2.2a of the operating rulings](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) and recorded as [`D-BMLT6`](#D-BMLT6) through [`D-BMLT8`](#D-BMLT8) (retaining their anchors for existing links).

| ID | Status | Decision | Consequence |
| :--- | :--- | :--- | :--- |
| <a id="D-BMLT1"></a>`D-BMLT1` | Designer's decision (built opt-in; the owner may overturn this) | Add `call-blocks`; retain `call-suspends` and `footer` during migration. | New runs select a capability, but no existing retained call is reinterpreted. |
| <a id="D-BMLT2"></a>`D-BMLT2` | Designer's decision (built opt-in; the owner may overturn this) | Keep gate, judge, review, and squash landing drain-owned. | MCP validation and waiting do not become a landing authority. |
| <a id="D-BMLT3"></a>`D-BMLT3` | Designer's decision (built opt-in; the owner may overturn this) | Deliver refusals as the original live MCP call's `isError: true` result (and `isError: false` for `surface_work` `kind: "surfaced"`). | Normal refusal repair keeps one session and one cache without resume. |
| <a id="D-BMLT4"></a>`D-BMLT4` | Designer's decision (built opt-in; the owner may overturn this) | Use a stock hook for normal success exit and `SIGTERM` as a bounded safety net. | A passing landing cannot burn another model turn. |
| <a id="D-BMLT5"></a>`D-BMLT5` | Designer's decision (built opt-in; the owner may overturn this) | Recover a dead blocked session with a normal prompt, never promptless replay. | Cross-slot transcript relocation is removed from the refusal path. |
| <a id="D-BMLT6"></a><a id="OQ-BMLT1"></a>`D-BMLT6` ([`OQ-BMLT1`](#OQ-BMLT1)) | Withdrawn under Section 2.2a; designer's decision (built opt-in; the owner may overturn this) | Use a dedicated `landing-settled.json` handoff file (`call_id` and `text: "Landing settled."`, written by `writeLandingSettlement`) as the `call-blocks`-only success terminal record. | Offer (`landing-offer.json`), refusal/`surface_work` answer (`landing-answer.json`), and success settlement (`landing-settled.json`) stay mechanically distinct while `call-suspends` coexists; authoritative outcome and settled commit identity stay in the drain store and Git. |
| <a id="D-BMLT7"></a><a id="OQ-BMLT2"></a>`D-BMLT7` ([`OQ-BMLT2`](#OQ-BMLT2)) | Withdrawn under Section 2.2a; designer's decision (unbuilt; the owner may overturn this) | Derive a finite MCP call timeout as `max(45 minutes, fast-gate + independent review budget + 5-minute settlement margin)` per [Section 0.4 of the operating rulings](../reference/operating-rulings.md#04-no-arbitrary-short-timeouts), failing preflight when the harness ceiling is shorter and routing post-offer transport timeouts to durable offer recovery. | Avoids arbitrary short timeouts and immortal dead-drain processes while preserving durable offer settlement on transport loss. |
| <a id="D-BMLT8"></a><a id="OQ-BMLT3"></a>`D-BMLT8` ([`OQ-BMLT3`](#OQ-BMLT3)) | Withdrawn under Section 2.2a; designer's decision (unbuilt; the owner may overturn this) | Require a deterministic local no-model startup capability probe verifying a blocking MCP round trip, post-tool or `Stop` exit with zero extra model turn after `landing-settled.json`, and configured timeout support before advertising `call-blocks` ([Section 3.5 of the operating rulings](../reference/operating-rulings.md#35-fake-driven-testing-and-native-backend-boundaries)). | Prevents silent release-drift regressions; binaries failing the probe stay on `call-suspends` or `footer`. |
| `OQ-EMS1` | Open (awaits owner) | Decide whether worker ending-call ingestion revises [`D-WM3`](../reference/tillr-working-methods.md#D-WM3) and the `land`-only 3-entry `flake_claims` cap from synchronous rejection to normalization/truncation (raised by [Land metadata limits, obstacle tool schemas, partial spend on reclaimed runs, and request split scope](./ending-metadata-and-partial-spend.md)). | Determines whether Pi, Claude MCP, and Native normalize over-limit `working_methods` and `flake_claims` or keep strict rejection with tighter schema hints. |
| `OQ-BMLT4` | Open (awaits owner) | Identify which Pi CLI or migration flags to drop on the Pi fork-removal path. | Prevents deleting active isolation or cross-backend flags without an upstream audit or explicit flag list. |
| `OQ-BMLT5` | Open (awaits owner) | Decide whether Pi keeps [Section 7.3](#73-retirement)'s staged proof and coexistence window or cuts over to default-on `call-blocks` and deletes `parked-tool-calls` immediately (reconciling [`OQ-NAB3`](./tillr-native-agent-backend.md#OQ-NAB3)). | Determines whether Pi fork removal lands in one cutover commit or three sequential slices across `tillr-run` and `tillr-drain`. |
