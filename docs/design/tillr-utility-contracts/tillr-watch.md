---
title: "Contract: tillr-watch"
status: accepted
stage: DECIDED
updated: 2026-11-29
tags: [tillr, contract, watch]
summary: "What tillr-watch provides and expects: evaluation, status, wait/seen, episode lifecycle and triage faces (ack, investigate, settle, claim-triage, record-triage, silence), live rule overrides (rule), and pre-flight lint, with agent-readable notice and status formats and the library's exit codes `0` to `5`."
depends-on:
  - ../tillr-utility-contracts.md
---

# Contract: tillr-watch

**Status:** The surface in sections 1 and 2 describes the code as it is, including the watch decisions `D-TW27`–`D-TW38`, `D-TW55`–`D-TW61`, `D-TW63` and `D-TW65`–`D-TW67` of [`../tillr-watch.md`](../tillr-watch.md). The pins listed under "To add" in section 4 are not built. This is one of the thirteen files of [every tillr utility has a written contract](../tillr-utility-contracts.md), which defines entry, expectation, contract example, reach-in and part, and holds the rules, the one open question and the build order. Which parts are contract and which are private is the designer's decision, and the owner may overturn it. The watch decisions named here, other than the owner ruling `D-TW64`, are designer's decisions the owner may overturn.

**What it is.** One Go program at `tools/tillr-watch`. The rule engine is the `watch` package of [the library](./tillr.md); this program gives it faces. A **watch rule** is a TOML table that names event kinds and a condition over them; when the condition holds, the rule opens an alert.

## 1. What it provides

### 1.1 Faces

| Face | Flags | What it does |
| :--- | :--- | :--- |
| `eval` | `--once --store --rules DIR [--root DIR]` | Evaluates every rule once and records alerts |
| `daemon` | `--store --rules DIR [--root DIR]` | Evaluates at start and on wakeups with no foreground delivery |
| `status` | `--store --rules DIR [--root DIR] [--json]` | Prints rule lines (`skipped`, `unreadable`, `out-of-scope`), unresolved `alert` lines (including optional `by=`, `until=`, and `item=`; JSON `by`, `until`, `item_id` from `tracking_item_id`), and `owner` attachment lines; opens the store read-only and writes nothing ([`../tillr-watch.md` Section 6.7](../tillr-watch.md#67-the-second-build-the-remaining-patterns-projections-and-the-alert-commands-d-tw27), [Section 6.9](../tillr-watch.md#69-rule-load-baselines-judging-only-events-from-a-rules-first-load-onward-d-tw66), [Section 6.10](../tillr-watch.md#610-tracking-an-alert-cause-with-an-open-queue-item-d-tw67)) |
| `wait` | `--store --rules DIR [--root DIR]`, optional `--owner`, `--follow`, `--seen-through SEQ`, and bounded-probe-only `--timeout` | Holds the owner's attachment lock, waits until a notice is pending, prints it (with `ack:` and `track:` hints), and prints the command that waits again. Omitting `--timeout` waits indefinitely and is the default for standing watchers; `--follow` remains attached after a batch. |
| `seen` | `--store --through SEQ`, and `--owner` | Records that notices up to a sequence number were seen |
| `ack` | `<alert-id> --store PATH --by ACTOR [--note TEXT]` | Claims an `open` episode (`acknowledged`) |
| `investigate` | `<alert-id> --store PATH --by ACTOR --cause TEXT --evidence TEXT` | Records root-cause investigation on an unresolved episode ([`../tillr-watch.md` Section 6.8](../tillr-watch.md#68-alert-investigation-mandatory-outcomes-tracking-item-links-and-variable-scoped-silences-d-tw64-d-tw65)) |
| `settle` | `<alert-id> --store PATH --by ACTOR --outcome (fix-rule\|fix-fault) --item ITEM_ID [--link-kind filed\|linked] [--cause TEXT --evidence TEXT]` | Settles an investigated episode by linking a filed or existing fix item (`D-TW64`, `D-TW67`) |
| `claim-triage`, `record-triage` | `<alert-id> --run RUN_ID ... --store PATH` | Claims an episode for alert triage and records `filed`, `linked` or `escalated` triage outcomes |
| `silence` | `<alert-id> \| --rule ID [--var K=V ...] ... --store PATH` (`silence list`, `silence lift`) | Creates, lists, or lifts episode- or variable-scoped silences backed by a tracking item and investigation (`D-TW65`) |
| `rule` | `list \| show <id> \| add <file> --by ACTOR \| tune <id> --set K=V... --by ACTOR \| reset <id> --by ACTOR \| export` (`--store --rules DIR`) | Lists, inspects, overrides, resets, or exports live rules |
| `lint` | `[<repo-or-dir>] [--charter PATH] [--workflows PATH] [--policy PATH]... [--rules PATH] [--no-shipped-rules]` | Static pre-flight validation of charter, workflows, backend policy, and watch rules ([`../tillr-watch.md` Section 7.2](../tillr-watch.md#72-tillr-watch-lint-checking-a-workflows-whole-configuration-before-it-runs-d-tw10)) |

| Exit | Meaning |
| :--- | :--- |
| 0 | Done; for `wait`, notices were printed |
| 1 | A negative decision: `wait --timeout` elapsed with nothing pending, or `lint` found errors |
| 2 | Usage error: bad flags, `--state` and `--store` both or neither, invalid episode, silence or triage arguments |
| 3 | A schema version this build does not read, or a store failure that stopped `wait` |
| 4 | An external dependency: unreadable rules or repository paths, SQLite or file I/O failure, a git failure |
| 5 | A bug: a recovered internal panic |

These are the library's exit codes (`record.ExitOK` to `record.ExitInternal`, the same constants every other utility answers with), in both `--store` and `--state` modes; the gate-only code `6` does not apply. The faces still print no record envelope.

### 1.2 What `wait` prints

On standard output, in this order: the line `TILLR_WATCH_NOTICE <n> pending, through_seq <seq>`; per notice a line `[alert <alert> <rule> <subject>, <severity>] <summary>` (prefixed with `"tracked fix <item_id> landed|closed[ (<state>)] and the condition persists: "` when reopened after a tracked item lands or closes; [`../tillr-watch.md` Section 6.10](../tillr-watch.md#610-tracking-an-alert-cause-with-an-open-queue-item-d-tw67)) with indented `check:`, `do:`, optional `omitted:`, `ack:`, and `track:` lines; a separator line; one JSON line per notice with `rule_id subject severity guidance events omitted`; and a line starting `re-arm:` holding the command to run next. That command always waits indefinitely: it preserves the backend and delivery options but never echoes `--timeout`, even when the completed wait was a bounded probe.

### 1.3 Go packages, records, events, tables

None of its own. The alert and rule event kinds and the four watch tables (`alert_episodes`, `foreground_delivery`, `watch_rule_overrides`, `watch_rule_baselines`) are the library's ([`./tillr.md`](./tillr.md)).

### 1.4 Files

It reads the rule files under `--rules`, reads Git refs under `--root` when a rule declares `git_refs:` (and static tuple files in `lint`), holds a shared POSIX record lock on `<store>.watch-attached/<sha256(owner)>.lock` during `wait` (queried read-only by `status`), and watches the store's write-ahead log to know when to evaluate again.

### 1.5 Names others match on

`TILLR_WATCH_NOTICE`, `through_seq` and `re-arm:` are read by the agent that runs `wait`. No program in the repository parses them (`rg -n 'TILLR_WATCH_NOTICE|re-arm:' tools -g '*.go' -g '!tools/tillr-watch/**' -g '!tools/tillr/watch/**'` returns nothing).

## 2. What it expects

| Expectation | Provider | Through | Where it is read |
| :--- | :--- | :--- | :--- |
| `OpenMigrated`, `OpenRead`, the transactions; `LoadRules`, `Evaluator`, `Notice`, `Rule` | [tillr](./tillr.md) | Go import | `main.go`, `wait.go` |
| That loading the `drain` package registers every event kind a rule may name, and with it the item, run and land kinds the drain links | [tillr-drain](./tillr-drain.md) | Go import, for no name | `main.go` |
| For each rule, the kinds it reads and the payload fields its text addresses. The two example rules read `drain.node-advanced`, `drain.refusal`, `drain.revert`, `drain.fixer-proved`, `boundary.check` and `land.landing` | [tillr-drain](./tillr-drain.md), [tillr-land](./tillr-land.md) | SQL on `events` | the rule files |
| The write-ahead log beside the store, changed by any writer | [tillr](./tillr.md) | files | `wait.go` |

Two things it cannot have. The gate's kinds are registered in a `main` package that nothing can link, so a rule naming `gate.verdict` is refused as unregistered. And a rule's payload path is checked against no list, so a renamed field makes the rule quietly match nothing.

## 3. Contract and private

**Contract:** the faces and their flags in [§1.1](#11-faces); the `status` `--json` keys (`rules`, `alerts` including optional `by`, `until` and `item_id`, and `owners`); the three marker words of [§1.5](#15-names-others-match-on); the JSON bundle line's six fields; that `status` and `lint` write nothing; and that refused episode mutations (`ack`, `investigate`, `settle`, `claim-triage`, `record-triage`, `silence`) leave the store untouched.

**Private:** the notice's wording, the separator line, and everything on standard error.

**The exit codes are the library's contract.** `0` to `5` as in [§1.1](#11-faces): a quiet `wait --timeout` is `1` (a negative answer: nothing fired), usage is `2`, an unreadable schema or a store failure that stops `wait` is `3`, and an external failure is `4`. Callers branch on the code, never on standard-error text.

## 4. How the contract is pinned

In `tools/tillr-watch`, in its fast suite.

- **Exists.** `TestWatchWaitFromQuietToFiring`, `TestWatchStatusReadOnly`, `TestWatchWritableFacesRequireExistingStore`, `TestFollowDelivery`, `TestClaudeRearmDelivery`. They append a `drain.refusal` with a payload typed by hand.
- **To add.** One example of `wait`'s output per situation (one notice, several, cut guidance), compared for the marker lines and the JSON line. A conformance test like every other Go utility's. (One example per exit code is built: `exit_codes_test.go` in `tools/tillr-watch` asserts each of `0` to `5` across both modes.)
- **Rules against their providers.** Each event entry in a provider's contract lists its payload fields. The rule loader's test reads those lists and fails a rule that addresses a field no entry has. The tests' hand-typed payloads are replaced by the provider's event examples.

## 5. Reach-ins to fix

Owned in this contract:

| ID | Reach-in | Fix | Slice |
| :--- | :--- | :--- | :--- |
| RI-46 | `tillr-watch` prints no envelope, answers 1 for every error and 2 for a wait that timed out, and has no conformance test. The gate's event kinds cannot be linked into it, so a rule that names one is refused. Its tables are not made by `tillr-store init` | Brought under the four pieces, or the difference written as its contract (exit codes `0`–`5` aligned in `94ca672e`) | 14 |

Cross-references to reach-ins owned in other contracts: `RI-42` ([`tillr-store.md`](./tillr-store.md#5-reach-ins-to-fix)).

## 6. Build slices

`tillr-watch` participates in Slice 14 (see [`tillr.md`](./tillr.md#6-build-slices)): bringing `tillr-watch` under the four pieces and clearing `RI-46`.
