# tillr-item - work items and the ledgers that hang off them

> [!WARNING]
> **Known gaps.** Two things about `tillr` are not what a first reading assumes:
> 1. **The observatory front end is a separate build** - a `tillr-view` built by a plain
>    `go build` answers 404 for the UI. The front end under `tools/tillr-view/web` is a
>    Node build, embedded only under the `observatory` build tag (`just observatory` does
>    both) or served from a directory named with `--web-dist`.
> 2. **A `tillr` installed from the pack is not this working tree** - the pack under
>    `yolo-packs/tillr` builds from its own mirrored copy of the source, which
>    `just pack-sync` regenerates. To run an edit under `tools/tillr*`, build the working
>    tree with `just tillr-build`.

## What this module owns

`tillr-item` writes and reads work items, and the three ledgers that attach to them:
decisions, mail deliveries, and criterion verdicts. `sync` materializes the item
blocks of the repository's tracked documents - the only intake from documents.
The `seed` command refuses with a pointer to `tillr item sync`. A fence entry
that names a lane's fork checkout names a checkout staging materializes for the
assigned lane, so `sync` does not warn that it is missing even on a fresh repository.
Other absent paths still receive the ordinary `path-missing` warning.

The design that splits this surface into `--help`, this README and the composition
skill is [`docs/reference/tillr-distribution.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-distribution.md).

## Reporting documents that owe the queue work

`reconcile` reads Vantage's planning index and reports every indexed document in
one of six cases: unstaged, terminal, built, accepted with item blocks, accepted
without item blocks, or held for a ruling or design work. The ordered rules and
path-derived item ids are defined in the
[queue-persistence reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-queue-persistence.md#document-reconciliation-tillr-item-reconcile).

```sh
tillr-item reconcile --root /path/to/repo
tillr-item reconcile --root /path/to/repo --store /path/to/state.db
```

This is a read-only report, not intake. It prints all six counts, each document's
case, and tracked Markdown paths under `docs/` absent from the index. Built
findings distinguish a saved `stage: BUILT` claim from completion inferred from
landed items. Missing graduation or decomposition work comes with a fenced
Markdown item block to paste into a document; `sync` imports that authored block.
Documents with unanswered questions list their ids, including blocked questions.

Without a store, only authored blocks count as carrying work. With an explicit
store, both its document references and authored blocks count; a missing store
refuses and is never created. An unreadable, empty, refused, or incomplete index,
invalid item block, or path-derived id collision refuses before any report is
printed. Run `tillr-item reconcile --help` for the optional index-command override.

## Naming the item

The single-item faces (`show`, `close`, `reopen`, `rank`, `schedule`, `dep`, `state`,
`supersede`, `place`, `class`, `wait-question`, `wait-condition`) take the item as
`--item <id>` (`--id` for `class`), or as one positional `[<id>]` before or after the
flags. `wait-condition` takes one or more items, so its positional ids are a list.
Giving two positional ids, giving conflicting ids, or an empty id exits 2. `answer-condition`
names a condition, not an item, so it takes no item id.

Faces that take a reason accept `--reason` or its alias `--why`. Setting both to different
text exits 2. The `reason`/`why` flags on `state`, `close`, `reopen`, `supersede`, `place`,
`class`, `wait-question`, `wait-condition`, and `answer-condition` share that rule.

```sh
tillr-item show item-example --store /path/to/state.db
tillr-item close item-example --store /path/to/state.db --reason "no longer needed" --by owner
tillr-item rank --store /path/to/state.db --rank m1 item-example
```

## Moving an item in the order

`place` moves one item first, last, before another item, or after another item.
The [observatory actions reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/observatory-actions.md#queue-order-and-places)
defines the order: terminal and parked items are excluded. The command emits an
`item.place` record with the item's position counted from 1, the count of items
in the order, and the event sequence. A normal move updates only that item's
order key and update receipt; an exhausted gap rewrites keys in the same
transaction without changing the other items' relative order. Self-placement
and a move to the position already occupied append no event.

```sh
tillr-item place --store /path/to/state.db --item item-example --to first
tillr-item place --store /path/to/state.db --item item-example --to last
tillr-item place --store /path/to/state.db --item item-example --before item-other
tillr-item place --store /path/to/state.db --item item-example --after item-other
```

Unknown items or neighbors are refused as `unknown-item`; terminal or parked
ones as `not-in-order`. Update events record `placed_by` and `placed_via`,
defaulting to `owner` and `cli`. Run `tillr-item place --help` for all flags.

## Recording which questions an item waits on

`wait-question` records the design questions one item waits on, so the drain holds it on those questions alone instead of on every open question in its design document. It writes two tables that store only the dependency edge, never whether a question is open.

```bash
tillr-item wait-question --store /path/to/state.db --item item-example --add docs/design/topic.md#OQ-7 --reason "t3 builds the answer to OQ-7"
tillr-item wait-question --store /path/to/state.db --item item-example --add docs/design/topic.md#open-questions --quote "Refresh in the background?" --reason "controls the 401 handler"
tillr-item wait-question --store /path/to/state.db --item item-example --drop docs/design/topic.md#OQ-7 --reason "t3 does not touch it"
tillr-item wait-question --store /path/to/state.db --item item-example --none --reason "waits on no question"
```

Exactly one of `--add`, `--drop` and `--none` is given, with `--reason`. `--add <doc>#<OQ-id>` names a marked question; `--add <doc>#<heading-slug> --quote <text>` names an unmarked prose question and stores a hash of that heading's section. `--none` records that the item waits on nothing, which takes a legacy item off the whole-document hold. An item with no recorded wait information keeps that whole-document hold.

## Recording outside condition waits

`wait-condition` attaches or drops a named outside condition wait on an open item, keeping the item in its ready state so one item can wait on multiple conditions at once and one `answer-condition` call releases every item waiting on that condition together. New requests can also declare condition waits at filing time with `request --wait-condition`.

```sh
tillr-item wait-condition --store /path/to/state.db --item item-example --condition "models present" --reason "needs /opt/models/qwen-7b.gguf"
tillr-item wait-condition --store /path/to/state.db --item item-example --condition "models present" --drop --reason "no longer needed"
tillr-item answer-condition --store /path/to/state.db --condition "models present" --by owner --why "placed /opt/models/qwen-7b.gguf"
```

A condition a worker proposes on its own is held with a triage status until someone settles it. `triage-condition` confirms that key as a shared condition (`--confirm`), or moves every wait on it onto another key (`--rename-to`). Its held runs stay held and no run is acquitted.

```sh
tillr-item triage-condition --store /path/to/state.db --condition "gpu weights missing" --confirm --by tillr-triage --why "distinct host precondition"
tillr-item triage-condition --store /path/to/state.db --condition "gpu weights missing" --rename-to "models present" --by tillr-triage --why "same missing files"
```

Run `tillr-item wait-condition --help`, `tillr-item answer-condition --help`, and `tillr-item triage-condition --help` for all flags.

## Adding and removing dependencies

`dep` adds or removes `blocked_by` scheduling edges on an existing item without rewriting
the rest of its record and without changing its place in the queue.

```sh
tillr-item dep --store /path/to/state.db --item item-example --add item-other
tillr-item dep --store /path/to/state.db --item item-example --remove item-other
```

`--remove` removes any `blocked_by` edge (or legacy `after` edge) to that target;
adding a target with `--add` when it is currently a legacy `after` edge promotes it to
`blocked_by`. Unchanged dependencies append no event.
It refuses an unknown item (`not-found`), a blank or unknown dependency target
(`edge-target-missing`), a self-dependency (`edge-self`), and any addition that would form a cycle
across the scheduling DAG (`edge-cycle`), and prints the resulting `item.record`
envelope. When `--add` adds a `blocked_by` edge to an item that already has a live run
or a recorded candidate awaiting its gate or landing, `dep` still writes the edge, sets
the `warning` field on the returned `item.record` payload, and prints one warning line
naming which of the two is true, the run id, and that the candidate will not be gated or
landed until the blocker finishes. Run `tillr-item dep --help` for all flags.

`--by <actor>` names who linked the waiters. With `--add` it also appends an `item.dep` event
(`item_id`, `added`, `added_by`) when a `blocked_by` edge is newly added, so a repair filed by
the mechanic carries `added_by: "mechanic"` and the blocker is promoted ahead of its waiters
([`operator-decisions-inside-tillr.md` §5.6](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#56-a-blocking-defect-moved-to-the-front)).
Without `--by`, only the usual `item.update` is written.

## Saving an idea

`idea` reads the owner's words from standard input and accepts the same destinations
as `place`. The [idea intake reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/observatory-actions.md#idea-intake-and-the-design-turn)
defines the item: design seat, first-line title, three fixed criteria, and the tracked
words path plus the configured paths as its fence.

```sh
printf 'Make the queue easier to read\n' | tillr-item idea --store .tillr/state.db --root . --to first
```

Configure the repository's `.tillr.toml` before saving:

```toml
[intake]
dir = "docs/ideas"
paths = ["docs/design/", "docs/tillr/roadmap.md", "docs/roadmap.md"]
```

The command preserves valid UTF-8 words of 1 byte through 256 KiB, not only
whitespace. It flushes `intake/<item-id>.txt` beside the store before creating
both the item and `idea_intake` row in one transaction. The row records SHA-256,
byte count, and the tracked words path. A failed store write leaves the file and
names it in the refusal; missing settings refuse `intake-not-configured` with
only the words file saved. Opening a missing, incompatible, or busy store does
not write an idea.

The id is `item-idea-` plus ten hash digits, lengthened on a collision. Identical
words answer the first item without changing its place or appending an event.
An `item.idea` result carries `item_id`, `place`, `count`, `event_seq`, and
`event_head_seq`; a retry of an item no longer in the order has place 0.
`words-empty`, `words-not-text`, and `words-too-large` name input refusals.
No tracked file is written by saving; the words reach the tree through the
idea's own landing. There is no reserved priority prefix.

### Consolidating the idea queue

Ideas pile up faster than they are worked. Keep the queue short:

- Search before saving. `tillr-item list --store .tillr/state.db` shows the open items;
  an idea that an open item already says is not a new idea, so add the detail to that
  item instead of saving a second one.
- Save one idea per sentence of intent. Two ideas in one save share one item and are
  harder to place, so split them.
- Place the ones that should run next with `--to first` or `--before <item>`. Ideas
  with no urgency can wait at `--to last`.
- An idea whose words are kept at `intake/<id>.txt` but has no item was refused for
  intake; fix the `[intake]` table in `.tillr.toml` and save the same words again.

## Filing a document triage

`doc-triage` files one item that checks a set of documents: is each still relevant,
and is it still accurate. The item runs the
[`doc-triage@v1`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/workflows/doc-triage@v1.json) workflow, described
in the [drain README](https://github.com/mschulkind-oss/tillr/blob/main/tillr-drain/README.md#document-triage), and its only
deliverable is one report. Name the documents as arguments after the flags, or name a
roadmap with `--roadmap`, or both:

```sh
tillr-item doc-triage --store .tillr/state.db --title "Two designs" docs/design/a.md docs/design/b.md
tillr-item doc-triage --store .tillr/state.db --title "Tillr roadmap designs" --roadmap docs/tillr/roadmap.md
```

A roadmap expands to every Markdown document under `docs/design/` that it links, in
first-link order and each once. Anchors, links outside `docs/design/` and links to
missing files are skipped. A named document must exist, or the face refuses. Named
documents come first, then the roadmap's. Run `tillr-item doc-triage --help` for the flags.

The item is written straight to the store. No document carries a block or a marker for
it, and nothing tracked is written when it is filed. Its fields:

- id `item-doc-triage-<date>-<slug>`, where the slug comes from the title. A second
  triage with the same id is refused as `item-exists`.
- the design seat and the `doc-triage@v1` workflow.
- `workflow_args` holding `{"docs": [...]}`, the document list.
- a fence of exactly one path, the report. It defaults to
  `docs/triage/<date>-<slug>.md`, and `--report` names another Markdown path under `docs/`.
- three fixed criteria: the report has one row per named document; every verdict cites
  its evidence; and no other file is changed.

It is placed last unless `--to`, `--before` or `--after` says otherwise. Every refusal
comes before the first write: `no-documents`, `too-many-documents` (above the `most`
the workflow file declares for `docs`), `title-required`, `report-path` (outside
`docs/`, or one of the triaged documents), `document-missing`, `document-not-markdown`
and `item-exists`. The answer is an `item.doc-triage` record carrying `item_id`,
`place`, `count`, `report` and `documents`.

The report recommends and edits nothing else. Acting on a recommendation is separate
work that the owner approves.

### Workflow arguments and store-declared items

An item record may carry `workflow_args`: the values for the top-level `args` of the
workflow it names. Its `workflow` field must name that workflow, or the record is refused
as `workflow-args-without-workflow`. Show answers the arguments. The drain binds them
when it loads the item's workflow, and refuses a missing, unknown, mistyped or oversized
argument there, as it does for a containing stage's `args`.

A **store-declared item** is an item whose record is its only declaration. The term is
coined here. It is either an item whose record carries `workflow_args`, for which no
document block has an attribute, or a [filed request](#filing-a-request), whose words
only the store holds. Sync therefore never counts a store-declared item in
`unshared_open`, and the drain never sends it to document triage. The `doc-triage` and
`request` faces file items of this kind.

## Filing a request

`request` files one piece of work straight into the queue. The request's words, read
from standard input, are its whole statement. The item runs an existing workflow,
constrained only by the repository's global deny-list (`config/tillr/deny-list.json`),
lands through the normal gate, and never has a document block. "Request" is the
[vocabulary's word](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-vocabulary.md#51-the-work-and-its-statement)
for an item that has no block.

```sh
printf '%s\n' 'Add two rows to yolo-packs/copilot-models/pack.toml: ...' |
  tillr-item request --store .tillr/state.db --root . --title "List two more Copilot models"
```

The request body comes from exactly one source: standard input (piped or redirected), `--body <text>`, or `--body-file <path>` (use `--body-file -` to read standard input explicitly). `--body` and `--body-file` are mutually exclusive, and `--body-file` reads at most the idea word limit plus one byte. An explicit empty `--body ""` is refused as `words-empty` and never falls back to standard input; an empty `--body-file ""` exits `2`. Piped and redirected input, `--body`, and `--body-file` store identical `request_words` bytes and produce the same item ID.

```sh
tillr-item request --store .tillr/state.db --root . --title "Fix X" --body "Fix X in tools/tillr-item/..."
tillr-item request --store .tillr/state.db --root . --title "Fix X" --body-file request.txt
```

When standard input is an interactive terminal and neither `--body` nor `--body-file` is given, `request` refuses immediately with exit code `2` and the hint `pipe body on stdin, pass --body/--body-file, or redirect </dev/null` instead of waiting for input. The check uses `isatty`, so `</dev/null` is not treated as a terminal.

The flags are `--title`, `--path`, `--seat`, `--criterion`, `--blocked-by`, `--express`, `--ordinary`, `--exclusive`, `--trunk-repair`, `--to`, `--before` and `--after`; run `tillr-item request --help` for their details. `--title` is required; `--path` is checked against `config/tillr/deny-list.json` (`denied-path`) and then ignored with a notice, because an item carries no list of allowed paths. `--seat` is an optional override: omitting it files a `build` request and records `seat_explicit` as false, and naming a seat records it as true. There is no `--workflow` flag: a request runs the `[workflows.default]` entry in `.tillr.toml` for its seat when one is set, and otherwise the built-in `single-worker@v1` (one run on the item's seat). `--criterion` (repeatable, at most four) adds criteria after the fixed four. `--blocked-by` (repeatable) names an existing item this request waits on and stores the dependency when the item is filed so it never looks ready. Requests are ordinary by default. Use `--express` only for exceptional repairs that cannot wait for ordinary capacity. `--ordinary` is still accepted for compatibility. `--express` cannot be combined with `--ordinary` or `--exclusive`. `--exclusive` marks the item `exclusive` (and ordinary) so the drain starts its nodes only when no other ordinary agent, candidate gate, base replay or trunk proof is running and starts nothing else until it ends. `--trunk-repair` marks the item as a trunk-repair task so its briefs omit the unproved-base warning and forbid `OBSTACLE: trunk`. `--to`, `--before` and `--after` place the item in the queue order (last by default).

`--filed-by <actor>` records who filed the item on its `item.add` event, and `--dedup-key <rule_id>:<cause_key>` records the key there too. A filing whose key matches an open or in-flight item joins that item, answers it with `deduplicated: true` and creates nothing. `--filed-by mechanic` also needs `--mechanic-run-id <run-id>` (default: `TILLR_RUN_ID`) and may create at most `8` new items per run; the ninth exits `2`. Joining an existing item does not count against the cap.

The face reads `config/tillr/deny-list.json` and the workflow file before the store's write transaction opens, so the
transaction does no I/O but the store's own. It writes the item (with `express` set only when `--express` is given) and a `request_words` row in that one transaction: the words byte
for byte, their SHA-256, and a hash of the title, seat, workflow, criteria,
express or exclusive choice and dependencies. Nothing tracked is written.

The id is `item-request-` plus ten digits of the words' hash, lengthened on a collision.
Filing the same words with the same choices again answers the first item's place
without writing anything. The same words with any other choice (including the express
choice) are refused as `request-differs`, naming the existing item. The four fixed criteria are:

1. The change does what the words ask, and nothing else.
2. The change is verified the way this repository's rules require: a test for new or
   changed behavior and `uvx vantage-check` for each changed Markdown document.
3. No `<!-- tillr: item … -->` comment is added, edited or relied on.
4. Nothing only the owner can decide is guessed. Leave the decision to the owner,
   with a question and its options.

The refusals are `words-empty`, `words-not-text`, `words-too-large`, `title-required`,
`title-braces`, `denied-path`, `workflow-reference`,
`workflow-missing`, `workflow-needs-args`, `workflow-required`, `criterion-empty`,
`criterion-braces`, `too-many-criteria`, `edge-target-missing`, `edge-overlap`, `request-differs`, `unknown-item` and
`not-in-order`. A `{{` in the title or a criterion is refused because the brief template
reads it as a placeholder; the words may hold anything. Every refusal comes before the
first write. The answer is an `item.request` record carrying `item_id`, `place`,
`count`, `seat`, `workflow`, `blocked_by`, `after` (when non-empty) and `words_size`. An identical refile
answers `item_id`, `place`, `count`, `event_seq` and `event_head_seq`. The
[drain README](https://github.com/mschulkind-oss/tillr/blob/main/tillr-drain/README.md#filed-requests) says how the drain runs one.

## Editing an open item in place

Open (non-terminal) items - including [filed requests](#filing-a-request) - can be edited in place with full append-only audit history (`item_edit_history` and `item.edited` events) using `edit`:

```sh
tillr-item edit --item <id> --store .tillr/state.db --by whale --reason "clarify scope" --words "Updated request wording"
tillr-item edit --item <id-a> --item <id-b> --store .tillr/state.db --by planner --why "align wording" --words "Shared wording"
tillr-item edit --batch edits.jsonl --store .tillr/state.db --by planner
```

`--why` is an alias of `--reason`. A repeated `--item` applies the same field edits to every named item in one transaction: any refusal rolls all of them back, and each item keeps its id, rank, runs, and edges while getting its own audit row.

Authorized actors (`--by` required: `operator`, `whale`, `owner`, `planner`, `fixer`, `designer`, etc.; `worker` and `verifier` are refused) may update `request_words` (`--words` / `--words-file` / `--words-stdin`, updating `words_hash` and `input_hash`), `--title`, `--task`, non-standard `--criterion` entries, `--seat`, `--path`, `--workflow`, `--express`, or `--timeout`. Terminal items, standard-criterion changes, and denied declared paths (`D-RA13`) are refused. Whenever `request_words`, `task`, or `criteria` changes, `edit_revision` increments and `item_criteria.state` is reset so prior verification verdicts are cleared (`CheckJudge` and `RecordVerdict` bind `EditRevision` and refuse stale verdicts as `edit-stale`). `show` projects `edit_revision` and `edit_history` newest-first.

`--timeout 3h` (`timeout_ms` in a batch entry or an `item.record`) gives one item its own wall timeout, the longest one agent run may last, for work such as a multi-hour benchmark. It applies to the item's write stages (stages whose agent may change files), except those on the `verify`, `review`, `docs` and `plan` seats. There it replaces the workflow stage's `timeout_ms`, the backend policy's `timeout_seconds` and the drain's `--default-node-timeout`. The lane lease follows it, because a lease expires at the run's timeout plus a short grace period. A run already in progress keeps its timeout; the new value applies from the next attempt. `--timeout 0` clears the override, including for an item returned for another attempt, and keeps the item's stored workflow selection. To keep measurements from competing with other work, also file the item with `--exclusive`.

## Calling for a request amendment

[Filed requests](#filing-a-request) also support append-only design amendments. `amend-call` records an
operator's call for an amendment: the flaw and the evidence. It decides nothing; the design
seat answers the call ([the reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-request-amendment.md)).

```sh
tillr-item amend-call <id> --store .tillr/state.db --flaw F1 --evidence "The slice table is the design seat's to mark"
```

`--flaw` (repeatable) names a flaw from [`config/tillr/request-flaws.json`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/request-flaws.json),
`F1` to `F7`; `--evidence` and `--store` are required, and `--now` injects the clock. The call
is stored in `request_rewrite_calls` with caller `operator` and status `pending`, and appends
an `item.rewrite-call` event. A call that arrives while another is pending on the item joins
it: the flaws are merged and the evidence appended, so one design turn answers both. The
refusals are `flaw-unknown`, `flaw-required`, `evidence-required`, `not-found`,
`not-a-request` (an item declared by a document block) and `split-parent` (call on the part
instead). The answer is an `item.rewrite-call` record.

The design seat's amendment is written by `RecordAmendment` in one transaction into
`request_amendments` and `request_criterion_replacements`, keyed on the item and the
statement's content hash, and appends `item.request-amended`; the answer to a call appends
`item.rewrite-answer`. It refuses a statement with no amendable reason (`F5` is a split),
a quote not found byte for byte in the saved words, a change to a standard criterion, a
filer criterion left out, or a criterion with a recorded verdict (`criterion-frozen`).
An amendment may also defer named cases (`deferred_cases`, with a mandatory
`remaining_followup` for unnamed cases) and `move` unjudged filer criteria in the same
transaction (`request_amendment_deferrals`), filing each follow-up with the original's
saved words followed by the deferred case (or linking an existing open item). `judge`
accepts `deferred_gaps` recorded idempotently via `item.amendment-gap` against the
owning follow-up. `release-deferred <followup-id> --owner-words <dated-verbatim-quote>`
records the owner's release of a deferred follow-up (`item.deferred-released`); a
follow-up closed without an owner release surfaces as needing the owner on both its own
and the original item's `show` output.
`show` then carries `amendments` (newest first, each replaced criterion with its `old_text`,
`new_text` and `reason`), `rewrite_calls` (including `no-change` answers), `deferral_summary`,
`deferred_from`, and `amendment_gaps`. The `judge`
face's `--amendment <id>` names the amendment the verifier judged under; a verdict under any
earlier one is refused as `amendment-stale`.

## State invariants

Item states, finished states, the ready/blocked/closed roles, and allowed moves come
from [the store's charter](https://github.com/mschulkind-oss/tillr/blob/main/tillr/definition/README.md), not from the item utility.
Print the charter with `tillr store charter --store <path>` (`definition` is an alias).
Stores without a recorded declaration use the embedded Git-landing charter, without a migration.

A distinct move must be listed in that charter; an unlisted move is refused as
`transition-not-allowed`, naming the source, destination, and charter. Leaving a
finished state additionally requires `--reason` and `--by` on `state` or `apply`;
the update event records `lifecycle_reason` and `lifecycle_by`. The closed role still
uses `close` and `reopen`, and a blocked-role state write still needs waiting metadata.

On `state`, entering any finished state accepts three optional flags:

- `--reason <text>` records why the item is finished as `lifecycle_reason`.
- `--by <actor>` records who decided as `lifecycle_by`.
- `--resolves-via <pointer>` records the evidence as `resolves_via`. The pointer is
  `item:<id>` for an item this store holds, `commit:<sha>` with a hexadecimal SHA,
  or `doc:<path>` with a nonblank path. Commit and document pointers do not require
  the referenced object to exist locally. An unknown item is refused as `pointer-unknown`.

The item row retains the most recent finished-state entry's values, `show` prints
those values, and the same `item.update` event carries them with `lifecycle_action: state`.
A subsequent finished-state entry replaces all three; omitted flags record empty values.
Leaving a finished state records its reason and actor in the event without replacing
that entry's stored evidence. Retrying the same state neither appends an event nor
replaces the stored evidence. A finished row with no recorded receipt stays readable; none is invented.
On Git-landing, `resolved-elsewhere` requires `--resolves-via` on `state` or
`apply`; the reason and actor remain optional for entry. An ordinary move to
`landed` requires completed criteria and current landing evidence, not these
flags. Leaving `landed` for `in-queue` requires reason and actor.

### Finish an item that already landed

If an open Git-landing item already has an unreverted landing and its remaining
work is covered by another commit or item, the operator can finish it without
recording criterion verdicts:

Use `tillr item state --state landed --finish-existing-landing` with the
operator's name, reason, and a `commit:<sha>` or `item:<id>` pointer to the
remaining work. See `tillr item state --help` for the required arguments. This writes an `item.update`
with `lifecycle_action: finish-existing-landing`, leaves the criteria and landing
history unchanged, and refuses a missing or reverted landing. A graph completion
alone is not a landing. The flag cannot be combined with `--require-verdicts`.
An ordinary move to `landed` still requires completed criteria.

### Other state-writing checks

`state --require-verdicts` refuses a move as `criteria-unjudged` unless every
criterion has an `item.verdict` event bound to the hash of its stored text. This
check runs in the state move's own write transaction, so appending a criterion
after earlier verdicts cannot finish unjudged work. Any recorded verdict counts;
it need not be `done`. A verdict recorded before the item's latest withdrawal (below)
does not count. The flag is opt-in: an ordinary state move does not run
this check. Hook completion always supplies it.

A state flag that cannot be stored on the requested move is refused as `flag-not-stored`,
naming the flag, even if its value is explicitly empty. `--reason` and `--by` are
supported for entering or leaving a finished state, entering the blocked role, or
releasing a blocked item to the ready role, or on a charter's `decision_moves` entry
(an unfinished-state move the charter marks as a decision; it stores both on the item row
and its `item.update` event, and a later unmarked move clears them); `--resolves-via` only for entering a finished
state; `--waiter` only for the blocked role. Blocking an item with `--by` records the
actor and reason on the `item.update` event with `lifecycle_action: block`, and releasing
a blocked item to the ready role with `--by` or `--reason` records them on the
`item.update` event with `lifecycle_action: release`, both without replacing
finished-state evidence. A same-state finished retry accepts its entry flags but leaves
the original evidence intact.

The states `abandoned`, `deleted`, and `in-progress` are frozen: a row holding one
stays readable, but no write may name one as a destination. Sync treats finished rows
and `abandoned` or `deleted` rows as finished for document-sharing counts; an
`in-progress` row still protects held work from being copied into a new
version-suffixed item.

The following rules describe Git-landing, including its refusal names
(`state-terminal` and the close/reopen guidance):

- **An item's state and its criteria's states are different writes.** An item's state says
  where the work stands; a criterion's state says what a judge found. One face moving both
  would make a criterion's freeze depend on a caller's care.
- **Finished claims need evidence.** Entering `landed` requires at least one
  criterion, all `done` (`landed-criteria-unmet`), and a current `landed` landing
  row or `drain.graph-completed` event naming the item (`landed-receipt-missing`).
  A receipt is current only after the latest return from `landed` to `in-queue`,
  or when no return occurred. Entering `resolved-elsewhere` requires a pointer to
  another stored item (`item:<id>`), a commit (`commit:<sha>`) or a document
  (`doc:<path>`), otherwise `resolved-pointer-missing`; a current receipt instead
  refuses it as `already-landed`. `show` prints the pointer. Importing an
  item that is already finished is accepted.
- **Landed and resolved items stay finished.** Once an item is `landed` or
  `resolved-elsewhere`, raw `state` writes cannot move it elsewhere except that
  a reverted `landed` item may return to `in-queue` through `state` with `--reason`
  and `--by`; `apply` cannot make that return. `apply` also
  cannot change its stored definition, including its title, criteria, blockers or
  fence. These changes are refused as `state-terminal`, naming the item and its
  current state. The existing `criterion-state` and `criterion-frozen` rules are
  checked first and keep their names even when a record changes other fields too.
  Writing the same state or applying the same definition succeeds without changing
  the item or appending an event. Verdicts followed by the move to `landed` still
  finish the item. `rank`
  changes rank alone, preserving the finished
  item's state and definition; raw `apply` cannot change that rank. Sync
  reports a landed item's remaining document block as stale and a resolved item's
  changed definition as frozen. It writes neither change and still syncs the
  file's other blocks.
- **A new blocked state move names who must act and why.** `state --state blocked`
  requires `--waiter` and `--reason`; either missing or blank is refused as
  `blocked-waiter-missing`. The waiter is `owner`, `design`, `plan`, or `item:<id>` for
  an item this store holds. Only `not-started`, `in-queue`, and `blocked` may move to
  `blocked`. The item stores `waiting_on` with `waiter` and `reason`, plus
  `underlying_state`, the state before the first blocked move. Updating a blocked
  item's waiter preserves that original state. Moving to `not-started` or `in-queue`
  clears all three values. `show` prints the stored metadata; a blocked row
  with none remains readable and says `waiter not recorded`. When an ordinary
  `item:<id>` blocker lands, the drain restores the waiting item's prior state on
  its next pass and records `item.wait-released`. No retry is required, even when
  an earlier run is unanswered. To return it to the queue immediately, use
  `tillr item state --item <id> --state in-queue` after the blocker lands.
- **Closing and reopening are explicit commands.** `close` accepts only
  `not-started`, `in-queue`, or `blocked`, records
  `close_reason`, `closed_at`, `closed_by`, and `closed_from`. An earlier step's
  landing does not prevent closing an open item or get reverted by the close.
  A landing that is still publishing refuses the close as `landing-in-progress`.
  Closing an item without a recorded `no_change` finding refuses as
  `close-has-open-dependents` whenever any non-terminal item still depends on it
  (`blocked_by`), naming the open dependents so the caller confronts them immediately
  (close them, remove the dependency, or reparent them).
  Blank reasons are `close-reason-missing`.
  `reopen` also requires a reason and actor and restores `closed_from`, preserving a blocked
  item's waiter, reason, and underlying state. Its reason and actor are recorded in
  the update event. Raw `state` and `apply` writes cannot close or reopen an item;
  their refusals name the command to use. Sync may update a closed item's definition
  but never reopens it or clears its blocked metadata. A closed row without a
  saved prior state remains readable; reopening it refuses as `closed-from-missing`.
  Both commands accept an optional `--now` clock, defaulting to the wall clock.
- **A verdict is the only writer of a criterion's state.** No other face moves one, which
  is what makes a recorded judgment the answer to "why is this criterion where it is".
  The one inverse is a **withdrawal**: `item.WithdrawVerdicts`, which the drain calls when
  it automatically reverts a landing, clears every criterion state the item carries and
  appends an `item.verdicts-withdrawn` event naming the cleared states, the reason and
  the actor. A reverted landing's verdicts judged a change the trunk no longer holds;
  withdrawn, they no longer freeze the definition (`definition-frozen`), so a design
  answer that amends the block syncs. An item with no state to clear records nothing.
- **A conflict is recorded once per transition.** A transition is a changed record of
  the same conflict: its routing, answer, report, origin run, document, or blocked
  criteria may change. A record equal in every field to that conflict's last record
  is not written and does not change the item's disposition. A longer report from a
  second failed run is new evidence, even when the status and design run stay the same.
- **A decision is superseded, never edited.** The superseded record stays and the new one
  names it, so the ledger reads in order.
- **A seat is a role, not a model.** An item names at most one seat. Its name starts with a
  lowercase letter and contains only lowercase letters, digits and hyphens. The backend
  policy declares which seats exist and maps each to a backend, and the backend names
  the model it runs. Swapping which model fills a seat, or moving the seat to another
  backend, is a policy edit that touches no item.
- **Sync is the only intake from documents, and it never destroys a local fact.** `sync`
  mirrors unparked design documents linked from configured `[sync] roadmaps` (or
  `--roadmap`) and their companion `*-plan.md` files into queue items, without
  requiring HTML comment directives in plain-Markdown roadmaps. Legacy document blocks
  (where still present) are written through the same record→row mapping `apply` uses,
  as documented in
  [the queue-persistence reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-queue-persistence.md#block-grammar-and-attributes).
  A new item is `in-queue`, or `not-started` when a roadmap's `## Icebox` or
  `## Exploration` section contains its block or links to its document. Parking also
  moves a stored `in-queue` item to `not-started` and clears its rank, through one
  `item.update` event. Only a whole sync can observe an item leaving every parked
  section and return a stored `not-started` item to `in-queue`, after every rank
  the store holds, even if the parked item retained an old rank. This also queues
  an item manually set to `not-started` whose document is not parked. Other states,
  runs and criterion states are preserved. The `item.sync` record lists these moves
  under `parked` and `unparked`; text output names them too. A dry run reports the
  same planned moves without writing. A new block may name its source with
  `from="<item id>"`: a keyed source, including a landed one, places it immediately
  after that source and earlier items placed by the same mark, in block order.
  A malformed source id is a finding; an absent or unkeyed source falls back to
  placing the item last. This mark never moves an existing item. Placement events retain
  `placed_from`, so retiring a sibling's block does not lose its placement history.
  Sync and `place` share key choice and respacing; crowded gaps can change other
  keys while preserving their relative order. A changed block updates the item's definition while no
  criterion carries a state, and is reported `definition-frozen` once one does.
  Parking and unparking still apply when the definition is frozen, using the stored
  definition rather than the changed block. A second run
  over unchanged documents changes no item and appends no event; it refreshes the
  saved sync observation.
- **Choose the roadmaps with repeated `--roadmap <path>` flags or `[sync] roadmaps` in `.tillr.toml`.**
  When `--roadmap` is omitted, `sync` falls back to `[sync] roadmaps` in `<root>/.tillr.toml`
  (`--roadmap` overrides `.tillr.toml`); when both are empty, `sync` imports every tracked
  Markdown document under `docs/`. When roadmaps are selected, `sync` imports only blocks
  sitting outside `Icebox`, `Exploration`, and `What this page/file does not cover` in a
  selected roadmap or in a non-roadmap, non-parked tracked Markdown document under `docs/`
  linked directly from such an unparked section. Links inside linked documents are not followed.
  Paths are repository-relative, must name existing tracked Markdown files, and
  need not have the filename `roadmap.md`. Invalid `.tillr.toml` files or roadmap selections
  refuse with exit `2` before opening a store writer. Scoped reads refuse symlink traversal
  on selected roadmaps and their direct links rather than import untracked targets. Repeated
  copies of one path are selected once.
  First-import entries interleave in selected roadmap order instead of roadmap path order.
  Every unfenced block outside the selected scope is skipped: never created, updated, parked,
  ranked, or checked for findings, and reported in deterministic `(file, line)` order in
  `skipped_blocks` (`{file, item_id}`), `skipped_count`, and `skipped: <file> <item_id>` lines
  in text output (`skipped <N>` appended to the summary line when nonzero). Pre-existing store
  rows for skipped items retain their definitions, states, and rank keys; missing keys are
  filled only for in-scope imported items. If source or saved-order placement would rewrite a
  skipped or unread item's crowded rank key, the entire narrowed sync refuses without writing;
  run a sync of every document for that placement.
  The `item.sync` payload's `scope` is `"all-documents"` or the ordered list of selected
  roadmap paths. Narrowed reports encode `unshared_open` and `stale_doc_blocks` as
  JSON `null` (not computed), and text says they need a sync of every document.
  They do not replace the last whole-sync residue observation or erase warnings
  for documents outside the selected set. `--dry-run` works with either scope.

  ```bash
  tillr item sync --store .tillr/state.db --root . --roadmap docs/tillr/roadmap.md --roadmap docs/roadmap.md
  ```

- **Validate one companion plan before landing with `--check-plan <plan.md>`.**
  `tillr item sync --check-plan <plan.md> [--root .] [--json]` validates `<plan.md>` against
  the working tree and its parent design without opening `.tillr/state.db`. It exits `0` on
  valid `SKETCH`/`DESIGN` plans (with zero `question` or `oq` directives) and valid `DECIDED`
  plans, and exits non-zero (`2`) with structured `plan-has-question` or `plan-task-invalid`
  findings otherwise.

  ```bash
  tillr item sync --check-plan docs/design/example-plan.md --root . --json
  ```

- **Mirrored roadmaps also materialize one `item-design-<slug>` item per uncovered outstanding design (Slice 1).**
  For every tracked design under `docs/` linked from a mirrored roadmap (excluding paired
  `<stem>-plan.md` files, designs with stage role `built` or `done`, and designs already
  covered by an unfenced item block or an unfinished item naming the design as `design_doc`),
  `sync` creates one `item-design-<slug>` row (`design_doc = <target>`, `body_ref = <target>`).
  `sync` reads Vantage's planning index (via `uvx vantage-check index --format json` or
  `--questions-cmd`) and fails closed without writing if the index cannot be read:
  accepted (`ready`) designs with zero unanswered questions (including `#OQ-*` `depends-on`
  fragments) get `seat = "plan"`, while open/unstaged or question-holding designs get
  `seat = "design"`. Designs linked only under a parked heading such as `## Icebox` enter
  state `blocked` with `waiting_on` `{waiter: "owner", reason: "icebox"}` and no rank
  (unparking when moved back to the spine); documentless Icebox list bullets are counted
  in `icebox_without_doc`. Unrouted unfinished `item-design-*` rows are closed, rows whose
  design reaches `built` or `done` move to `resolved-elsewhere` (`doc:<target>`), and
  `design-without-item` warnings and `design_without_item` rows are retired for mirrored
  roadmaps.

- **Read faces show places, not stored keys.** A [place](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/observatory-actions.md#queue-order-and-places)
  counts from 1 across the full order; parked and finished items have no place.
  Empty keys count after keyed items, in item id order. A writing sync fills those
  empty keys in that same order, one item update each in its own transaction;
  opening or migrating a store never does. New and newly unparked items with no
  key are added after every key the store held when sync began. A record
  may carry the `rank` field through `apply`; `apply`
  also accepts `place` (ignoring it on write) and keeps an existing item's stored
  rank when `rank` is omitted, so a record read with `show` can be passed back to
  `apply` unchanged without moving in the queue.
- **First-import order follows the roadmaps.** Every tracked `docs/**/roadmap.md`
  is a roadmap, taken in path order. Its entries, read top to bottom outside
  `Icebox` and `Exploration`, are its own item blocks and the first links to
  tracked documents holding item blocks. A linked document's blocks stay in
  document order within that entry. Links to other roadmaps are not entries;
  a document reached by two roadmaps belongs to the first roadmap that reaches it.
  Sync takes one entry from each roadmap in turn, then the next entry from each;
  items in documents no roadmap reaches follow in path and document order.
  A new item without a usable `from` gets its first place last, in that order.
  Stored items in the order without a key go last before new imports, in item id
  order. Sync never changes the relative order of items already placed; only
  insertion by `from` into an exhausted gap may rewrite their keys, without
  changing that order. Appended keys are allocated as a batch, not extended once
  per item. The `item.sync` record's `placed` list and text output name each item
  given a place, ordered by its final place number, with its source when placed
  by `from`, and never its key. A dry run reports the same planned places and
  writes nothing.
- **A whole writing sync saves its residue counts in the same transaction.** The
  item-owned `item_sync_residue` table holds one row: the sync time, ids of open store
  items no document declares (`unshared_open`), the oldest one's last write, and ids
  of landed items whose blocks remain (`stale_doc_blocks`). Each whole sync replaces
  that row even when no item changes. A dry run leaves it alone; a caller supplying
  only some documents must set `SyncInput.Partial` and also leaves it alone. Status
  reads this observation, not documents, so its timestamp names when counts were computed.
- **A document with a finding writes no definition; the others are written.** A missing or
  malformed id, a duplicate id, no paths, no `c1`, an unknown attribute, a malformed seat name, or a
  `blocked_by` naming nothing a block declares or the store holds is reported with its file
  and heading, and the face exits `1` after the other documents are applied. A path that
  does not exist yet is a warning, since the slice may create it. Missing keys on
  items already in the order are still filled independently of document findings.
- **Rank changes priority, not an item's definition.** `tillr item rank` requires an
  existing item and an explicit `--rank` token. It changes only rank, `updated_at` and
  `event_seq` bookkeeping, appending one `item.update` event in the same transaction.
  State, criteria, fence, dependency edges, workflow and runs remain unchanged, including
  on finished or closed items. Repeating the stored rank changes nothing and appends
  no event. An empty token clears priority; an omitted token is refused. Tokens use
  `0123456789abcdefghijklmnopqrstuvwxyz`, compared as strings;
  an empty rank sorts after every recorded priority. `--now` is optional and defaults
  to the wall clock.
- **Class switches a non-terminal item between ordinary and express lanes.** `tillr item class`
  updates `items.express` in place on any non-terminal item (`not-started`, `in-queue`, or
  `blocked`), recording an `item.update` event with the actor and reason while preserving
  the item's ID, rank, attempt history, criteria, and dependencies. Terminal items
  (`landed`, `resolved-elsewhere`, `closed`) are refused cleanly.
- **A mail delivery is acknowledged once, by a named session.** A second acknowledgement is
  a refusal and not a second row.

## Automatic prose rewrites

Sync keeps prose findings advisory by default. When the shared settings reader finds
`prose.rewrite = true` in the repository settings, each non-landed item with a
`prose-unmarked` or `prose-shape` finding gets one stored `rewrite-<item id>` item.
A repeated sync leaves that rewrite's identity, state and criteria alone. The rewrite
uses the build seat, fences only the source document and carries four fixed criteria:
rewrite its title and section prose to the guide; preserve the protected directive
fields; preserve every criterion's meaning and number; and pass the prose check.
These generated items are not missing document declarations in sync's residue count.

```toml
# .tillr.toml; absent file or key means false
[prose]
rewrite = true
```

The common reader refuses non-boolean values and unknown keys in this table. Sync's
dry run reports proposed rewrites without writing them. The
[drain's rewrite lifecycle](https://github.com/mschulkind-oss/tillr/blob/main/tillr-drain/README.md#prose-rewrites-before-build)
holds the original and checks the candidate before the gate.

## Standalone invocation

```sh
tillr-item show
tillr-item decision list
tillr-item sync
tillr item rank --store .tillr/state.db --item item-042 --rank am
tillr item class --store .tillr/state.db --id item-042 --express --why "promote to express"
tillr item close --store .tillr/state.db --item item-042 --reason "not doing this" --by owner
tillr item reopen --store .tillr/state.db --item item-042 --reason "wanted again" --by owner
```

`show` and the read verbs are what an external reviewer needs: they answer from one store,
name what is not there rather than guessing, and write nothing. `sync --dry-run` is the same
for the documents: it prints what a sync would create, update and refuse, with the two
residue counters - `unshared_open`, the open store items no block declares, and
`stale_doc_blocks`, the blocks whose item this store already holds as `landed` - and writes
nothing. The sync report also carries `document_fed`: true when at least one
stored item, in any state, has a document block. The drain uses this same comparison
for its [document-fed workflow prerequisite](https://github.com/mschulkind-oss/tillr/blob/main/tillr-drain/README.md#document-fed-workflow-prerequisite);
sync itself neither dispatches triage nor changes the queue’s readiness rules.

## Showing a design's questions

```sh
tillr item show --store .tillr/state.db --item item-042 --root .
tillr item show --store .tillr/state.db --item item-042 --root . --questions-cmd "my-index index --format json"
```

When an item names `design_doc`, `show` reads its unanswered questions through the
shared Vantage index reader in [`tools/tillr/vantage`](https://github.com/mschulkind-oss/tillr/blob/main/tillr/vantage), the same
reader the loop and view use. The default command is
`uvx vantage-check index --format json`; `--questions-cmd` overrides it with a
whitespace-separated command and arguments, just as in the loop. It runs at `--root`.
Questions are read anew at show time and never stored.

`questions_source` names the design document. `questions_status: "known"` means the
index answered; each unanswered question carries `question_id`, `text` (the index's
full title) and `state`. Only `answered` is settled: blocked and unfamiliar states
remain in the list. A successful read with no unanswered questions is known, not
unknown. With no design reference, all these question fields are omitted.

If the command is missing, fails, or returns a refused or invalid index, `show`
still prints the item with exit 0, `questions_status: "unknown"` and
`questions_reason` explaining why. The omitted question list in that case does not
mean there are none. A missing design document remains a `design-doc-missing`
rejection, distinct from an index failure.

## Listing a store's items

```sh
tillr item list --store .tillr/state.db
tillr item list --store .tillr/state.db --state landed --state resolved-elsewhere
```

`list` reads one store snapshot without writing or migrating it and prints one
`item.list` record. Its `payload.items` array contains every item, including finished
items, in item-id order. Each entry contains `item_id`, `title`, `state`, `blocked_by`,
`after` (when non-empty) and `updated_at`. Blockers and `after` targets are the stored dependency ids in id order, not just those
that currently hold work; `updated_at` is the item's last update in UTC, in RFC 3339
format. No body or design document needs to exist for an item to be listed.

With no state filter, every state is included. Repeating the state filter selects
items matching any of its exact values, without duplicates. Values with no matches
produce no entries. An empty store or a filter matching nothing returns
`payload.items: []` with exit 0. The command requires an existing store; a missing
store is a usage error, not an empty queue. Run `tillr item list --help` for its flags.

## Written judge verdicts

`judge` is the shared intake for a judge's written verdict file, following
[the judge output contract](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-judge-and-lifecycle.md#21-topology-relative-to-gate-and-land-d-jl1).
It checks every stored criterion before recording any, then writes one `item.verdict`
per criterion in a single transaction. It never moves the item's own state; the caller
routes the outcome. A refused file changes no criterion and appends no verdict event.

```sh
tillr item judge --store .tillr/state.db --item item-example --input eval.output --head <full-candidate-sha> --actor 'run=review-run;session=review-session' --judged-actor 'run=writer-run;session=writer-session' --workflow <selected-workflow> --evaluator-node <node> --graph-sha256 <stored-graph-sha256> --dry-run
```

The file is a JSON object, not a record envelope:

```json
{
  "evaluated_head": "<full-candidate-sha>",
  "evaluated_tree": "<candidate-tree-sha>",
  "outcome": "pass",
  "verdicts": [
    {
      "criterion_id": "c1",
      "criterion_hash": "<sha256-of-stored-criterion-text>",
      "verdict": "done",
      "claim_class": "verification-only",
      "reason": "The cited test proves the required behavior.",
      "evidence": ["tests/example.test.go", "commit:<candidate-sha>"]
    }
  ]
}
```

Include exactly one entry for every criterion. Each entry needs its stored text's
SHA-256 hash, its stored claim class, a nonblank reason, and a nonempty list of
single-token evidence locators (paths, commit references, URLs or record ids, not prose).
Entries may also carry `waiting_on` for the caller's blocked-state routing; intake
retains that payload in its checked result but does not route it. Unknown fields and
duplicate JSON keys are refused. Any `actor` or `judged_actor` field, including an
empty or null field anywhere in the file, is refused as `actor-in-output`.

The caller supplies identities and the persisted evaluator binding. Run and session identities can be
written as `run=<id>;session=<id>` (optionally with `;route=<route>`). The compact
forms `node:run_ids:route` and `run_ids:routes` locate comma-separated run ids by
position, whatever their spelling. A compact identity can also use
`node:run_ids:session:route` when the session is `session-` prefixed or a UUID.
Use tagged identities for opaque session ids or routes containing colons. Ambiguous
identities are refused as `actor-provenance`. Shared run or session handles are
refused as `self-judging`; a shared model route is not. The
candidate head must be a full commit SHA in the current Git repository; intake
resolves its tree independently and compares both with the file. Intake reads the
selected graph from `workflow_selections`, checks `workflow`, `evaluator_node`, and
`graph_sha256` (SHA-256 of its exact stored bytes), and requires the stored criterion
class in the evaluator's `judge_classes`. An agent cannot judge `owner-only`.

Direct `verdict record` agent payloads require the same binding and full
`evaluated_head` / `evaluated_tree`; the CLI confirms the pair against Git.
The optional `--head`, `--workflow`, `--evaluator-node`, and `--graph-sha256` flags
fill omitted payload fields but cannot contradict them. Human and mechanical
verdicts need no binding. A verdict that cites `grant_id` is refused as
`grant-retired`; stored `item.grant` events remain readable.

`outcome` is `pass` only when every entry is `done`; otherwise write `fail`.
The command prints `pass`, or the first applicable outcome in the order `defective`,
`blocked`, `not-done`, with exit codes 0, 10, 11 and 12 respectively. A refused file
prints an `item.rejection` record and exits 1. `--dry-run` performs the same checks
through a read-only store transaction, without migration or writes. Without it,
valid failing verdicts are recorded too. `--landed <full-sha>` adds that commit to
both `landed` and `evidence` on each `done` verdict only. The optional `--now` clock
lets tests inject a timestamp; otherwise the current UTC time is used.

An item directive can opt in with `judge="agent"`. Sync stores this as `judge_mode`,
and show prints it (empty means no agent judge requested). Any other directive value,
including an explicitly empty one, produces `invalid-judge`, naming its block.
This request alone does not start a judge: dispatch and outcome routing are separate
steps in [the judge lifecycle invariants](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-judge-and-lifecycle.md#7-named-lifecycle-invariants).

## Hand-driven review comments

```sh
tillr item comments take --store .tillr/state.db --doc docs/design/example.md --vantage http://localhost:8001 --repo tillr
```

Intake reads Vantage's public review interface and prints one generated item id, or nothing
when no comment is pending. It writes the batch and its design-seat item in one transaction;
that item's fence includes the document, its existing companion plan, and roadmaps linking
to it. Generated ids end in a numeric batch counter, and `sync` excludes them from its missing-definition count. A document with an
open batch does not get another one.

The [designer-session reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-designer-sessions.md#the-words-this-design-uses)
defines batches and desks. When `[comments]` is configured in `.tillr.toml`, the drain polls
Vantage automatically after each document's quiet window; this command is the hand-driven path.

## Managing worker outside-work reports

`outside-work` inspects, promotes, or reversibly dismisses worker-surfaced
outside-work reports recorded in `item_followups`.

```sh
tillr-item outside-work list --store .tillr/state.db [--pending] [--mode continue|block]
tillr-item outside-work file <followup_link_id> --store .tillr/state.db --by <who>
tillr-item outside-work dismiss <followup_link_id> --store .tillr/state.db --by <who> --reason <text>
```

`list` prints matching `item_followups` rows (`--pending` restricts to `pending-triage`
and legacy `held-at-limit` reports, `--held` is kept as a compatibility alias, and
`--mode` filters by `continue` or `block`). `file` promotes a `pending-triage`,
`held-at-limit`, or `dismissed` report into an ordinary queue item (or deduplicates
against a matching open item), coalesces sibling pending duplicates sharing
the same `dedup_key` or normalized title, and re-points any owner-parked
`mode = "block"` waiters onto the target item. `dismiss` marks a `pending-triage`
or `held-at-limit` report as `dismissed` while keeping its full row in `item_followups`
so it remains auditable and promotable later. Run `tillr-item outside-work --help` for
all verbs and flags.

## Exporting and importing queue snapshots

`export` and `import` serialize and restore store-owned queue state across `.tillr/state.db`
without scraping internal SQLite tables or committing queue snapshots to Git.

```sh
tillr-item export --store .tillr/state.db --out /tmp/queue-export.json
tillr-item export --store .tillr/state.db --include-finished --out /tmp/queue-export.json
tillr-item import --store .tillr/state.db --input /tmp/queue-export.json
```

`export` opens the store read-only and writes a deterministic `item.queue-export`
(`record_version = 1`) JSON envelope to `--out` (or stdout when `--out` is omitted),
covering active items (and finished items when `--include-finished` is set) in exact
`items.rank` order, inline `<store-dir>/intake/<id>.txt` bytes for `idea_intake`,
`item_criteria` (`claim_class`, `live_check`), `item_edges` (`kind`), `request_words`,
amendments/deferrals/left-undone, splits, comments, `item_followups`,
`document_dependencies` / `document_change_notices`, `item_question_waits` /
`item_question_overrides`, `holds`, `decisions`, `mail_deliveries`, and conditional
`workflow_selections`.

`import` validates envelope metadata, SHA-256 word hashes, and foreign keys, then
restores store-declared and synced items idempotently inside one `s.WriteTx` (emitting
`item.add`, `item.update`, `decision.record`, `mail.send`, and `mail.ack` events,
resetting `leased` items to `in-queue`, and stripping unmapped pre-rewrite commit pins).

## Stamping design-audit frontmatter

`stamp-audit` writes or clears the top-level `design-audit` YAML frontmatter key on
frontmatter-bearing design documents with unanswered open questions so a cold
`tillr item sync` against an empty store parks already-audited documents in `blocked`
(`waiting_on: owner`) instead of re-dispatching `seat: design`.

```sh
tillr-item stamp-audit --root /path/to/repo docs/design/example.md
tillr-item stamp-audit --root /path/to/repo --all-open-oqs --dry-run
tillr-item stamp-audit --root /path/to/repo --clear docs/design/example.md
```

Named documents with zero unanswered open questions or without YAML frontmatter are
refused. `--all-open-oqs` stamps every routed `open`-stage frontmatter-bearing
document with unanswered questions idempotently, `--dry-run` prints planned changes
without writing, and `--clear` removes `design-audit:` to force a re-audit on the next
sync. Run `tillr-item stamp-audit --help` for all flags.

## What it refuses

- **A record from another system** - `producer.system` must be `tillr`. Any other
  value is refused as a record from another system, with exit 2, before opening the
  store. The producer's utility need not be `item`: tillr's other programs also
  produce item records.
- **An unknown item payload field** - `apply` refuses fields outside the item record's
  supported payload shape, including fields inside criteria, with exit 1 and an
  `item.rejection` record whose rule is `unknown-field` and whose reason names the
  field. For example, `"kind": "finding"` inside the payload is refused, not silently
  discarded. The refusal changes no item, criterion, dependency, request or event,
  even when the record repeats an already applied request's idempotency key (the key
  that makes a repeated request return its original result without another write).
- **A declared path under the repository's deny list** - `apply` (optional `--root`),
  `request` (`--path`), `idea` and `doc-triage` check structured declared paths against
  `<root>/config/tillr/deny-list.json` before opening a write transaction and refuse any
  match with exit 1 and `denied-path`, naming the matched entry and its `reason`
  ([the reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-request-amendment.md#5-filing-time-declared-path-deny-list-check)).
- **A state move the item's own state machine does not allow** - refused, with the item
  unchanged and no event.
- **A verdict with no criteria to move** - refused: an item with no criterion retires
  nothing.
- **An edge to an item that is not in the store** - refused, in the same transaction that
  would have written the item.
- **A noun whose verb it does not have** - refused, naming the verbs it does.

## Test

`go test ./...` in this directory builds the binary and drives every face against a scratch
store, plus the item package's own suite for the schema and the record-to-row mapping.
