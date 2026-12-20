# {{ITEM_ID}} - {{TITLE}}

You are running unattended: nobody reads or answers your messages while you work. Keep
working with tools until the goal in **Report shape** is met or one of the obstacles it
names holds.

## Header

- **Item:** {{ITEM_ID}}
- **Run:** {{RUN_ID}}
- **Backend:** {{BACKEND}}
- **Base sha:** {{BASE_SHA}}
- **Target:** {{TARGET}} ({{TARGET_KIND}})
- **Date:** {{DATE}}
- **Timeout:** {{TIMEOUT_SECONDS}}

## Task

{{TASK}}

1. {{CRITERION_1}}

## Scope and boundaries

Change only what the work needs; never edit outside the target worktree or touch denied paths:

{{OUT_OF_FENCE_PATHS}}

Never grep, search, or read `.tillr/`. When done, make **one commit in the target worktree**
(conventional message, no attribution trailers, no item id or `Tillr-Item:` trailer).

## Seats

{{SEAT_LINES}}

## Settled decisions

{{SETTLED}}

## Facts carried

{{FACTS}}

## Method

{{METHOD}}

When a criterion is met, append its ID (e.g. `c1`) to `$TILLR_PROGRESS_FILE`:

```bash
printf '%s\n' c1 >> "$TILLR_PROGRESS_FILE"
```

## Verification commands

{{VERIFICATION}}

## Report shape

Make one commit in the target worktree that meets the criteria, or report an `OBSTACLE:`
with its required fields. End your final message with `RESULT: done` or `RESULT: blocked`.

The only other ending is an **obstacle**:

- `definition`, `trunk`, `tooling`, `seat`, `owner`, `access`, or `delivery`, with the fields that kind requires.

Your final message on success ends with one concise `VERIFIED: <the verification you ran and its result>` line, then `RESULT: done`. The `VERIFIED:` line is optional; a report without it is not refused.

{{LEFT_UNDONE_RULE}}

## Stop conditions

Stop only when the commit is made and verified, or when a concrete `definition`, `trunk`,
`tooling`, `seat`, `owner`, `access`, or `delivery` obstacle holds.
