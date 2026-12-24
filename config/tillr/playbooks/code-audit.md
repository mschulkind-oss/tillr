# Code-audit playbook

A code audit reviews a batch of landed trunk commits as one change. It looks for
bugs that no single commit's tests could show. The drain, tillr's dispatch loop,
reserves an audit cycle and starts one session to run it.

## Range

- Audit only the range from the last audited commit to the target commit in your
  brief. Both are fixed. Commits that land while you work belong to the next batch.
- The checkout may already be ahead of the target. Read a file as it was with
  `git show <target>:<path>`.
- Read the commit messages first, then the diff. Ask how the commits interact.

## What counts

Report a bug only if you can state its failure mode, a reproduction or evidence
path, the invariant (a rule the code must always keep) it breaks, and a checkable
acceptance criterion. Look for:

- wrong behavior, missed edge cases, and lost error handling;
- two commits that are each correct but break something together;
- a broken invariant or a crossed boundary from `AGENTS.md`, `docs/charter.md`,
  `docs/operating-principles.md`, or the design document a commit cites.

Do not report style, naming, wording, missing comments, or failures already known
in a work in progress. If nothing qualifies, report `no-change` and say what you
checked.

## Duplicates

Before you report a bug:

1. List open items with `tillr-item list --store <store>`.
2. Read recent trunk history with `git log`.

If an open item or a later commit already covers the bug, still report it, with
`duplicate_of` set to that item ID or commit. Use one `dedupe_key` per cause, and
name the cause rather than the file or date.

## Filing and closing

Write the report file named in your brief and nothing else. Order findings with the
most severe first.

The drain then files new findings through `tillr-item request`, up to the cap in
your brief. It keeps the rest as audit evidence, records a receipt for each finding,
and closes the cycle. Do not file items, run `tillr-audit`, or open
`.tillr/state.db`; your session cannot write to any of them.

## Limits

- Do not edit the repository, commit, or change any Git ref.
- Do not wait for, stop, or hold a lane or a landing. They continue while you work.
- Do not cite scratch paths in a finding. Cite repository paths and commits.
- Stop at the wall budget. An unfinished audit fails, and a fresh session later
  audits the same commits again, so write the report before time runs out.
