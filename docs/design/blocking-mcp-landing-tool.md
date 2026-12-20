---
title: "A blocking MCP call can replace harness-specific landing suspension"
status: in-review
stage: DESIGN
updated: 2026-12-20
tags: [design, landing, mcp, harness, stock-backends]
summary: "Replace parked-tool-calls and promptless session replay with a stock MCP ending tool that validates, publishes an offer, blocks in the live harness process, and returns refusal text or a settled acknowledgement from the drain."
next: "Rule OQ-BMLT1 through OQ-BMLT5, then turn this design into an implementation plan."
depends-on:
  - ../reference/tillr-landing-call.md
  - ./landing-principles.md
vantage:
  status-chip: true
design-audit:
  content-sha256: "ac039c0eecbe19c52ced4d47c6e6fa8d77e85fe6e0923de16eb840bcc9dae651"
  open-oqs:
    - OQ-BMLT1
    - OQ-BMLT2
    - OQ-BMLT3
    - OQ-BMLT4
    - OQ-BMLT5
    - OQ-EMS1
---

# A blocking MCP call can replace harness-specific landing suspension

**Status:** 2026-12-16. Proposed, nothing built. Current landing claims were verified by reading the named surfaces and by `rg 'parked-tool-calls|call-suspends|landing-offer|landing-answer' tools config docs/reference/tillr-landing-call.md`; the search found the current Pi extension, Claude MCP, drain handoff, and capability records described below.

> **In short.** Let a normal MCP ending tool stay blocked while `tillr-drain` gates, judges, and lands the committed offer. A refusal becomes the call's error result in the same live session; a success becomes a short acknowledgement followed by a stock harness hook, so no harness fork or promptless resume is needed.

**Why it matters.** `parked-tool-calls` is a compatibility tax paid to preserve warm sessions. Replacing process suspension with ordinary blocking keeps the same user experience while moving the special behavior into an MCP server and configured hooks that stock harnesses can run.

**The shape.** The worker calls `land`, `obstacle`, `no_change`, or `surface_work`; the MCP server owns local validation and one atomic offer write; the drain remains the sole gate, judge, and landing authority; a hook ends a settled successful session.

**Cost.** Each blocked ending call keeps its harness process and memory alive, requires a per-call timeout above the gate budget, and needs recovery logic for a harness or container dying while the drain is still settling the offer.

**Start at:** [Section 3](#3-call-blocks-moves-suspension-into-the-mcp-tool) for the protocol and ownership rules. [Section 5](#5-trade-offs-and-mitigations) carries the failure cases.

**Needs your ruling:** [`OQ-EMS1`](#OQ-EMS1) (worker ending-call metadata bounds, raised 2026-12-20 by [Land metadata limits, obstacle tool schemas, partial spend on reclaimed runs, and request split scope](./ending-metadata-and-partial-spend.md)), plus [`OQ-BMLT1`](#OQ-BMLT1), [`OQ-BMLT2`](#OQ-BMLT2), [`OQ-BMLT3`](#OQ-BMLT3), [`OQ-BMLT4`](#OQ-BMLT4), [`OQ-BMLT5`](#OQ-BMLT5).

**Reads with:** [the current landing-call reference](../reference/tillr-landing-call.md) (the behavior this design replaces), [landing principles](./landing-principles.md) (the serial landing and gate invariants that stay unchanged), and the [`git-lean` charter](../../config/tillr/charters/git-lean/README.md) (the smallest rollout lane).

---

## Implementation status

Recorded 2026-12-16 from `git log --oneline -n 40` on the branch this section was committed to; each SHA below is an ancestor of `HEAD` (`git merge-base --is-ancestor <sha> HEAD`). The status line above predates these commits and is superseded by this section for implementation state. All 6 of 6 implementation slices have landed on `main`.

| Slice | Commit | Landed change |
| :--- | :--- | :--- |
| 1 | `251365af` | `call-blocks` ending capability and the `AwaitLandingResponse` / `IsBlockingCallPending` protocol helpers. |
| 2 | `ab605b0b` | Opt-in `--blocking` MCP landing-tool handler. |
| 3 | `e3fdebb9` | Worker timer pause (`pauseableWall` and `silenceWatchdog`) while a blocking landing call is pending. |
| 4 | `ba95a38e` | `tillr-drain` `EndingCallBlocks` settlement and post-commit `landing-answer.json`. |
| 5 | `56256cf5`, `5abd4804` | Pi adapter blocking mode, `preflight.sh`, and `keep-going.ts` endings. |
| 6 | `3fe7bef3`, `28189d21` | Claude launcher opts into `call-blocks`, and `call-blocks` lanes refuse promptless resume. |

The implementation remains opt-in through `TILLR_CALL_BLOCKS=1` or a staged `ending-capability=call-blocks`. The open questions [`OQ-BMLT1`](#OQ-BMLT1) through [`OQ-BMLT5`](#OQ-BMLT5) remain open for owner decision; the proposed decisions in [Section 10](#10-decision-ledger) remain unsettled.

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

1. **Distribution and verification.** Every drain must build, pin, probe, and roll a compatible Pi instead of running the upstream binary already present in the environment.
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

A local rejection is a normal MCP error result with `isError: true`. It never writes `landing-offer.json`, never pauses worker timers, and lets the model fix the problem in the current turn. `unknown` offer-check outcomes retain the existing policy: record them and pass the offer to the authoritative gate rather than treating infrastructure uncertainty as a worker refusal.

### 3.3 Offer publication and blocking wait

After validation, the MCP server atomically writes `landing-offer.json` with the same existing identity, base, commit, tool, transcript metadata where available, and optional structured fields. Standard MCP `tools/call` carries no harness `tool_use_id` (Claude Code's `_meta["claudecode/toolUseId"]` is harness-specific), so the MCP server uses a harness-supplied call identifier when present and mints a fresh `call_id` when the harness does not supply one. It then blocks the MCP request on a local filesystem wait, not a model request and not a new `tillr-run` process. The write has one owner: the MCP ending server. The drain never rewrites the offer.

A single live `run_id` may publish sequential offers `C1 -> C2` without exiting (for example, after a `surface_work` answer or a gate refusal on `C1`, the worker continues in-turn and later calls `C2`). The wait therefore recognizes only terminal records bound to the active `call_id`:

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

A single live `run_id` may therefore publish sequential offers `C1 -> C2` without exiting: the worker fixes and commits a new candidate and calls the tool again, with the MCP server minting a fresh `call_id` (unless the harness supplies a new tool-call ID) for `C2`. The same `call_id` can be redelivered after an MCP transport glitch, but the drain records one immutable answer and the server must return identical text for that call. Any later asynchronous `after-merge` `revert` occurs after `landing-settled.json` has already exited the live harness at `landed`, so it always uses [Section 4.2](#42-harness-or-container-relaunch-during-gate)'s normal-prompt recovery path.

### 3.6 Success settlement and clean exit

After the drain has accepted the landing path at `landed` (when the fast-gate merge lands on trunk) or closed `no_change` (or `surface_work(mode="block")`), it atomically writes `landing-settled.json` with `call_id`, outcome, and the settled commit identity. Writing `landing-settled.json` at `landed` lets the live harness exit immediately without waiting for asynchronous heavy trunk proof (`proven`); any later asynchronous `after-merge` `revert` always uses [Section 4.2](#42-harness-or-container-relaunch-during-gate)'s normal-prompt recovery path. The waiting MCP server returns a small acknowledgement such as `Landing settled.` with `isError: false`.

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
3. If the gate, judge, review, or conflict refuses synchronously, the drain records `landing-answer.json`. A still-live MCP request receives it as the call result. A dead session is relaunched with a normal prompt containing that answer and the branch state. Any later asynchronous `after-merge` `revert` (after `landing-settled.json` has already exited the live harness at `landed`) always uses this normal-prompt recovery path with the revert answer and branch state.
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

It does not pause safety ceilings around the drain, gate, judge, or tool call. The pause starts only after the atomic offer write succeeds and stops as soon as the active `call_id` receives its answer or settlement, so sequential offers `C1 -> C2` inside one live `run_id` pause and resume cleanly per call. A malformed or local offer failure remains an ordinary active worker failure.

### 5.3 Tool-call timeout policy

The stock harness controls transport timeouts. The adapter records the chosen value and fails preflight if it is shorter than the configured gate plus review envelope. The default should exceed normal gate time but remain finite so a dead drain cannot hold a harness forever. Exact timeout and failure routing are [`OQ-BMLT2`](#OQ-BMLT2).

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

For a backend whose stock release cannot terminate from the post-tool event, the Stop hook plus the drain `SIGTERM` safety net is the compatibility contract. The model turn must still not run before termination; if a stock harness always starts a model turn before a usable stop event, it cannot claim `call-blocks` and must remain on another capability. [`OQ-BMLT3`](#OQ-BMLT3) records the acceptance probe for that boundary.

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

Then remove the Pi `parked-tool-calls` requirement from `pi --features` gating, remove the private Pi roll dependency, and retire replay-only resume paths when no retained `call-suspends` calls can need them. Because the blocking MCP server includes `surface_work` and preserves `isError: kind !== "surfaced"`, `parked-tool-calls` can retire without breaking `surface_work`. The fork can be deleted from build policy only after replay retention and in-flight runs are reconciled; deleting a binary first is not migration evidence.

As verified on 2026-12-20, moving Pi from opt-in `call-blocks` to default-on and deleting `parked-tool-calls` spans more than `tools/tillr-run/backends/pi/`:

- [`tools/tillr-run/backends/pi/ending-capability`](../../tools/tillr-run/backends/pi/ending-capability) currently declares `footer`, and `recordEndingCapabilities` in [`tools/tillr-drain/drain/landing_call.go`](../../tools/tillr-drain/drain/landing_call.go) overrides it for Pi by calling `probePiEndingCapability` (`probePiEndingCapabilityWithTiming`), which probes `pi --features` for `parked-tool-calls` and returns only `call-suspends` or `footer`.
- [`tools/tillr-run/backends/pi/pi-harness.sh`](../../tools/tillr-run/backends/pi/pi-harness.sh) sets `PI_REQUIRED_FEATURES="parked-tool-calls"` and runs `pi --features` unless `TILLR_ENDING_CAPABILITY=call-blocks`, `TILLR_CALL_BLOCKS=1`, or `TILLR_PI_FEATURES` is set.
- [`tools/tillr-run/backends/pi/run-pi`](../../tools/tillr-run/backends/pi/run-pi) selects `call-blocks` only when `TILLR_CALL_BLOCKS=1` or staged `ending-capability` holds `call-blocks`, otherwise exports `TILLR_CALL_SUSPENDS=1` for `call-suspends` and invokes `tillr-run pi-landing-call-held` ([`tools/tillr-run/pihelper/landing_call_held.go`](../../tools/tillr-run/pihelper/landing_call_held.go)) for promptless `--session` replay. Under `call-blocks`, `awaitEndingCall` in [`tools/tillr-run/backends/pi/ending-call.ts`](../../tools/tillr-run/backends/pi/ending-call.ts) polls `landing-answer.json` and `landing-settled.json` directly.
- `run-pi` passes 18 Pi CLI flags (`--print`, `--mode`, `--model`, `--thinking`, `--no-session`, `--no-tools`, `--no-skills`, `--no-context-files`, `--no-prompt-templates`, `--no-mcp`, `--no-extensions`, `-e`, `--session`, `--session-id`, `--subagents-model-settings`, `--exclude-tools`, `--skill`, `--append-system-prompt`). Neither `tools/tillr-run/backends/pi/` nor the reference or roadmap docs define a retired trio of fork-only flags (`rg -n 'three legacy|fork-only flag' tools/tillr-run/backends/pi docs/reference docs/tillr` on 2026-12-20 returned no matches).
- `PiDialect` in [`tools/tillr-run/extract/dialects.go`](../../tools/tillr-run/extract/dialects.go) and `usageFields` / `Details` in [`tools/tillr-run/extract/usage.go`](../../tools/tillr-run/extract/usage.go) parse `turn_end` `message.usage` (`totalTokens`, `input`, `output`, `cacheRead`, `cacheWrite`, `reasoning`, and `cost.total`), outside `tools/tillr-run/backends/pi/`.
- [`OQ-NAB3`](./tillr-native-agent-backend.md#OQ-NAB3) (owner ruling, 2026-11-27) states verbatim: *"I want to keep the pi backend, at least for now. Long time till we get rid of that."* Its ledger keeps `mschulkind-oss/tillr-pi` alongside `backends/pi/` until superseded.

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

   <!-- vantage: question id=OQ-EMS1 leaning="Option A — revise worker ending-call ingestion across Pi, Claude MCP, and Native to normalize and UTF-8-truncate non-critical working_methods fields and cap working_methods and flake_claims lists at 3 entries while running forbidden-token hygiene checks before truncation and keeping tracked ValidateEntry strict." -->

   Raised 2026-12-20 by [Land metadata limits, obstacle tool schemas, partial spend on reclaimed runs, and request split scope](./ending-metadata-and-partial-spend.md#1-clause-1a--land-and-no_change-metadata-limits-working_methods-flake_claims) (Flapboard TILLR-221). Today [`D-WM3`](../reference/tillr-working-methods.md#D-WM3) (enforced in [`tools/tillr-run/run/working_methods.go`](../../tools/tillr-run/run/working_methods.go), [`tools/tillr-run/backends/pi/working_methods.ts`](../../tools/tillr-run/backends/pi/working_methods.ts), [`tools/tillr-run/claude/landing.go`](../../tools/tillr-run/claude/landing.go), and [`tools/tillr-run/native/ending.go`](../../tools/tillr-run/native/ending.go)) and [Section 2.1 of the landing call reference](../reference/tillr-landing-call.md#21-the-land-call) (`validateFlakeClaims` in [`land.ts`](../../tools/tillr-run/backends/pi/land.ts) and `validateFlakeClaimsList` in [`claude/landing.go`](../../tools/tillr-run/claude/landing.go)) synchronously reject `land` / `no_change` offers when `working_methods` fields exceed byte/count limits or `flake_claims` exceeds 3 entries. Because the saved request did not name `D-WM3` and the live validators match `D-WM3`, owner authorization is needed before revising worker ingestion:

   - **Option A (recommended). Revise worker ending-call ingestion from rejection to normalization/truncation.** Normalize and UTF-8-truncate over-limit `working_methods` text fields (`summary`, `commands`, `symptom`, `recipe`, `retire_when`), cap list lengths (`working_methods` at 3, `commands` at 8, `paths` at 16, `flake_claims` at 3) per [Section 1.2 of the draft design](./ending-metadata-and-partial-spend.md#12-candidate-normalization-contract-if-oq-ems1-selects-option-a), run forbidden-token hygiene checks **before** truncation, keep structural/identity errors (`method_key`, unknown keys, duplicate keys, missing required `flake_claims` `selector`/`evidence`) synchronously rejected, and keep tracked `ValidateEntry` ([`tools/tillr-item/item/working_methods.go`](../../tools/tillr-item/item/working_methods.go)) strict. Update `D-WM3` and `docs/reference/tillr-landing-call.md` when built.
   - **Option B. Keep `D-WM3` and the 3-entry `flake_claims` cap as strict synchronous rejections.** Leave runtime rejection unchanged on `land` and `no_change`, and only advertise the byte/count bounds more prominently in the ending-tool JSON schema descriptions.

   _Leaning:_ Option A. Normalizing non-critical metadata bounds prevents valid work from failing its ending call while preserving pre-truncation hygiene checks, strict tracked-file validation, and consistent rules across Pi, Claude MCP, and Native.

   **Answer:**
   > _(empty; fill in when decided)_

2. <a id="OQ-BMLT1"></a>💬 **OQ-BMLT1: Which durable success record should close the blocked call?**

   <!-- vantage: question id=OQ-BMLT1 leaning="Option A — landing-settled.json as the call-blocks-only terminal record, because offer, refusal, and success remain visibly distinct." -->

   A successful `land` must wake an MCP request that is still running, while an absent or stale record must not look like success. Today the system already has `landing-offer.json` and `landing-answer.json`, but no shared success record. We need to choose a shape that remains easy to reconcile after process death.

   - **Option A. A dedicated `landing-settled.json`.** The drain writes one file with `call_id`, outcome, and settled commit. This is explicit and leaves `landing-answer.json` refusal-only, but adds a third terminal handoff record.
   - **Option B. Use `landing-answer.json` for both outcomes.** Add `kind: "settled"` and let `isError` depend on kind. This minimizes files, but muddies the existing meaning of answer and makes refusal-only guards easier to get wrong.
   - **Option C. Write a generic `landing-terminal.json`.** This creates one extensible terminal envelope, but requires compatibility handling for the old answer path immediately.

   _Leaning:_ Option A. Add a dedicated `landing-settled.json` while `call-suspends` still exists; the extra file makes success, refusal, and an interrupted offer mechanically different.

   **Answer:**
   > _(empty; fill in when decided)_

3. <a id="OQ-BMLT2"></a>💬 **OQ-BMLT2: What should the ending MCP timeout envelope be?**

   <!-- vantage: question id=OQ-BMLT2 leaning="Option B — derive a finite timeout from the configured gate and review envelope, with a 30-minute minimum and an explicit retry/hold path after transport loss." -->

   The ending tool must outlive a normal gate, but a dead drain must not pin a harness indefinitely. Worker and gate durations vary by repository, and a fixed adapter constant can become too short for a valid review. The operator needs one finite policy with a clear transport-loss recovery path.

   - **Option A. Use one fixed 30-minute call timeout.** Simple to explain and test, but may be wrong for repositories with a configured longer gate or review budget.
   - **Option B. Derive from the configured envelope with a floor.** Set the call timeout to at least the gate plus independent review budget plus a bounded settlement margin, with a 30-minute minimum. This tracks policy but makes timeout provenance part of preflight.
   - **Option C. Disable the harness tool timeout.** Preserves the live call through every wait, but turns a dead drain into an immortal idle process.

   _Leaning:_ Option B. Derive a finite timeout and route timeout after publication to the durable offer recovery path, never to a second offer or implicit refusal.

   **Answer:**
   > _(empty; fill in when decided)_

4. <a id="OQ-BMLT3"></a>💬 **OQ-BMLT3: What proves that a stock harness can safely support `call-blocks`?**

   <!-- vantage: question id=OQ-BMLT3 leaning="Option B — require a startup capability probe covering a blocking MCP round trip, post-tool or Stop exit, configured timeout, and no model turn after settlement." -->

   The design cannot rely only on an MCP server listing. A harness may support MCP but ask for another model turn before a hook can stop it, or it may impose a short hidden call timeout. Capability selection must distinguish a truly safe stock harness from one that merely starts the server.

   - **Option A. Accept a declared backend configuration.** Maintain a versioned allowlist of known releases. This is cheap, but release drift can silently burn another model turn or lose refusal delivery.
   - **Option B. Probe the installed binary at startup.** Run a local, no-model fixture that blocks an MCP call, emits a simulated terminal record, invokes the configured post-tool or Stop path, and checks that the process exits without a second turn. This costs startup time and a small fake protocol, but verifies the installed release.
   - **Option C. Trust an end-to-end smoke run before enabling policy.** This is accurate for a deployment, but leaves `call-blocks` selection implicit and can fail late after real work is staged.

   _Leaning:_ Option B. Require a deterministic local startup probe; retain a fallback capability when the installed stock binary fails it.

   **Answer:**
   > _(empty; fill in when decided)_

5. <a id="OQ-BMLT4"></a>💬 **OQ-BMLT4: Which Pi fork or migration flags should be dropped on the Pi fork-removal path?**

   <!-- vantage: question id=OQ-BMLT4 leaning="Option A — verify against stock upstream Pi first and drop only flags that stock upstream Pi rejects, plus pi --features and Pi-only migration env vars when parked-tool-calls retires." -->

   A filed Pi fork-removal request asks to remove *"the three legacy fork-only flags"* (and its criterion names *"the three legacy Pi fork CLI flags"*), but neither `tools/tillr-run/backends/pi/` nor the reference or roadmap docs define a three-flag set (`rg -n 'three legacy|fork-only flag' tools/tillr-run/backends/pi docs/reference docs/tillr` on 2026-12-20 returned no matches). [`pi-harness.sh`](../../tools/tillr-run/backends/pi/pi-harness.sh) checks only one fork feature (`PI_REQUIRED_FEATURES="parked-tool-calls"` via `pi --features`). [`run-pi`](../../tools/tillr-run/backends/pi/run-pi) passes 18 Pi CLI flags—including `--no-context-files`, `--no-mcp`, `--exclude-tools`, `--session-id`, and the extension-registered `--subagents-model-settings`, each of which enforces active trim, probe isolation, design-seat tool stripping, cold-session creation, or subagent policy scoping—and reads three migration environment variables (`TILLR_CALL_BLOCKS`, `TILLR_CALL_SUSPENDS`, and `TILLR_PI_FEATURES`, with `TILLR_CALL_BLOCKS` also read by [`tools/tillr-run/backends/claude/run-claude`](../../tools/tillr-run/backends/claude/run-claude)). A worker cannot guess which flags to delete without risking silent breakage of isolation or Claude compatibility.

   - **Option A. Verify against stock upstream Pi first, then drop only unsupported CLI flags and retire `pi --features` with `parked-tool-calls`.** Run a verification pass against an unmodified stock upstream Pi binary to identify which CLI flags (if any) upstream Pi rejects and to confirm its `turn_end` usage schema; drop only those verified flags (replacing any lost isolation in adapter code) and retire `pi --features`, `TILLR_CALL_SUSPENDS`, and `TILLR_PI_FEATURES` when [`OQ-BMLT5`](#OQ-BMLT5) retires `parked-tool-calls`.
   - **Option B. Name the exact three Pi CLI flags in this ruling and drop them from `run-pi` / `pi-harness.sh` directly.** Specify the exact three CLI flags to remove (and accept the resulting change in startup trim, tool exclusion, probe flags, or session flags) without waiting for an upstream binary audit.
   - **Option C. Drop the three adapter migration environment variables (`TILLR_CALL_BLOCKS` on Pi, `TILLR_CALL_SUSPENDS`, `TILLR_PI_FEATURES`) and leave Pi CLI flags unchanged except `pi --features`.** Retire the three environment toggles in `tools/tillr-run/backends/pi/` once Pi uses `call-blocks` unconditionally (keeping `TILLR_CALL_BLOCKS` in `tools/tillr-run/backends/claude/run-claude` until Claude also defaults on).

   _Leaning:_ Option A. Audit against stock upstream Pi first so no active confinement or subagent-policy CLI flag is removed on speculation, and remove `pi --features`, `TILLR_CALL_SUSPENDS`, and `TILLR_PI_FEATURES` alongside `parked-tool-calls` retirement under [`OQ-BMLT5`](#OQ-BMLT5).

   **Answer:**
   > _(empty; fill in when decided)_

6. <a id="OQ-BMLT5"></a>💬 **OQ-BMLT5: Should Pi default `call-blocks` on and delete `parked-tool-calls` immediately, or follow the staged `git-lean` proof and coexistence window?**

   <!-- vantage: question id=OQ-BMLT5 leaning="Option A — follow Section 7.2 and Section 7.3 in three slices: verify stock upstream Pi turn_end usage and git-lean matrix first, default Pi to call-blocks across tillr-run and tillr-drain with one coexistence window, then delete parked-tool-calls and pi-landing-call-held." -->

   [Section 7.3](#73-retirement) gates defaulting `call-blocks` on behind stock Pi and stock Claude Code passing the `git-lean` matrix ([Section 7.2](#72-proving-sequence)) and keeps `call-suspends` for one migration window before deleting `parked-tool-calls` gating and promptless replay. In addition, [`OQ-NAB3`](./tillr-native-agent-backend.md#OQ-NAB3) (owner ruling, 2026-11-27: *"I want to keep the pi backend, at least for now. Long time till we get rid of that."*) currently records `mschulkind-oss/tillr-pi` staying alongside `backends/pi/`. Defaulting Pi to `call-blocks` also requires changing `recordEndingCapabilities` / `probePiEndingCapability` in [`tools/tillr-drain/drain/landing_call.go`](../../tools/tillr-drain/drain/landing_call.go) (outside `tools/tillr-run/backends/pi/`), and verifying `turn_end` usage lives in [`tools/tillr-run/extract/dialects.go`](../../tools/tillr-run/extract/dialects.go) and [`tools/tillr-run/extract/usage.go`](../../tools/tillr-run/extract/usage.go).

   - **Option A. Keep the staged retirement sequence ([Section 7.2](#72-proving-sequence) and [Section 7.3](#73-retirement)) in three sequential slices.** First verify stock upstream Pi `turn_end` usage parsing in `tools/tillr-run/extract/` and pass the `git-lean` matrix with opt-in `call-blocks`; next default Pi to `call-blocks` across `tools/tillr-run/backends/pi/` and `tools/tillr-drain/drain/landing_call.go` while keeping `call-suspends` for one coexistence window; finally delete `parked-tool-calls`, `pi --features` gating, and `pi-landing-call-held`, clarifying that `backends/pi/` stays supported under [`OQ-NAB3`](./tillr-native-agent-backend.md#OQ-NAB3) on stock upstream Pi while retiring the `mschulkind-oss/tillr-pi` fork dependency.
   - **Option B. Waive the `git-lean` matrix and coexistence window for Pi and cut over in one change.** Waive [Section 7.3](#73-retirement)'s proving and coexistence gates for Pi (accepting that any remaining retained `call-suspends` Pi sessions fall back to normal-prompt recovery), clarify that [`OQ-NAB3`](./tillr-native-agent-backend.md#OQ-NAB3) retains `backends/pi/` on stock upstream Pi without the fork, expand build scope to include `tools/tillr-drain/drain/landing_call.go` and `tools/tillr-run/extract/`, default Pi to `call-blocks`, and delete `parked-tool-calls` and `pi-landing-call-held` immediately.
   - **Option C. Keep `call-blocks` opt-in on Pi until [`OQ-BMLT1`](#OQ-BMLT1)–[`OQ-BMLT3`](#OQ-BMLT3) are settled for both Pi and Claude Code.** Defer both the default flip and `parked-tool-calls` removal, and allow only the independent `turn_end` usage verification in `tools/tillr-run/extract/` to proceed now.

   _Leaning:_ Option A. Prove stock upstream Pi on `git-lean` and verify `turn_end` usage first, then flip the default across `tillr-run` and `tillr-drain` with one migration window before deleting `parked-tool-calls` and `pi-landing-call-held`.

   **Answer:**
   > _(empty; fill in when decided)_

## 10. Decision Ledger

No owner ruling is settled yet. The engineering defaults are the leanings above and remain overturnable.

| ID | Status | Ruling | Consequence |
| :--- | :--- | :--- | :--- |
| <a id="D-BMLT1"></a>`D-BMLT1` | Proposed | Add `call-blocks`; retain `call-suspends` and `footer` during migration. | New runs select a capability, but no existing retained call is reinterpreted. |
| <a id="D-BMLT2"></a>`D-BMLT2` | Proposed | Keep gate, judge, review, and squash landing drain-owned. | MCP validation and waiting do not become a landing authority. |
| <a id="D-BMLT3"></a>`D-BMLT3` | Proposed | Deliver refusals as the original live MCP call's `isError: true` result. | Normal refusal repair keeps one session and one cache without resume. |
| <a id="D-BMLT4"></a>`D-BMLT4` | Proposed | Use a stock hook for normal success exit and `SIGTERM` as a bounded safety net. | A passing landing cannot burn another model turn. |
| <a id="D-BMLT5"></a>`D-BMLT5` | Proposed | Recover a dead blocked session with a normal prompt, never promptless replay. | Cross-slot transcript relocation is removed from the refusal path. |
| `OQ-EMS1` | Open | Decide whether worker ending-call ingestion revises [`D-WM3`](../reference/tillr-working-methods.md#D-WM3) and the 3-entry `flake_claims` cap from synchronous rejection to normalization/truncation (raised by [Land metadata limits, obstacle tool schemas, partial spend on reclaimed runs, and request split scope](./ending-metadata-and-partial-spend.md)). | Determines whether Pi, Claude MCP, and Native normalize over-limit `working_methods` and `flake_claims` or keep strict rejection with tighter schema hints. |
| `OQ-BMLT1` | Open | Choose the durable success record. | Determines terminal-file reconciliation. |
| `OQ-BMLT2` | Open | Choose the timeout derivation and margin. | Determines how long a live call may wait. |
| `OQ-BMLT3` | Open | Choose the stock harness proof required for capability selection. | Determines which releases may advertise `call-blocks`. |
| `OQ-BMLT4` | Open | Identify which Pi CLI or migration flags to drop on the Pi fork-removal path. | Prevents deleting active isolation or cross-backend flags without an upstream audit or explicit owner list. |
| `OQ-BMLT5` | Open | Decide whether Pi keeps [Section 7.3](#73-retirement)'s staged proof and coexistence window or cuts over to default-on `call-blocks` and deletes `parked-tool-calls` immediately (reconciling [`OQ-NAB3`](./tillr-native-agent-backend.md#OQ-NAB3)). | Determines whether Pi fork removal lands in one cutover commit or three sequential slices across `tillr-run` and `tillr-drain`. |

## 11. Acceptance criteria

The design is ready to implement when all five open questions ([`OQ-BMLT1`](#OQ-BMLT1)–[`OQ-BMLT5`](#OQ-BMLT5)) are ruled and an implementation plan can prove these observable outcomes:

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
