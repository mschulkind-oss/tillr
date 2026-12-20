# Document evidence rules

The full rules behind the summary in [AGENTS.md](../../AGENTS.md#documents-state-the-evidence-never-cite-scratch): what a tracked Markdown file may cite, how the gate checks it, and the exact spellings the checker accepts. Read this before writing evidence into a document.

A doc must not cite a path in the durable scratch directory as evidence of what
happened. That scratch is retention-managed and outside the project, so the citation
expires and a reader cannot tell an expired one from a claim that was never true.
State the command, the result and the date instead, and copy an artifact into the
repo beside the doc if it must be kept. These are the two spellings:

```text
$YOLO_DURABLE_DIR/...      .yolo/durable/...
```

The gate's `scratch` check ([`tools/gate/checks/scratch.json`](../../tools/gate/checks/scratch.json))
fails a tracked Markdown file that cites one in prose or inline code; a command in a fenced
block is a specimen, not a citation, and is not read. A documented *location* - a tool's
intended output directory - is the one exception, each named in the check's allowlist with the
reason it stays.

**A commit sha is evidence only when HEAD contains it.** A document that cites a commit
as proof - "the suite counts are in commit X" - claims a reader can go and read that
commit. A sha that lived only on a lane branch, or that a history rewrite orphaned, cannot
be checked, and a reader cannot tell it from a claim that was never true. The gate's
`citations` check ([`tools/gate/checks/citations.json`](../../tools/gate/checks/citations.json))
refuses a line added to tracked Markdown that cites one (`git merge-base --is-ancestor
<sha> HEAD` says no). When the unlanded citation is the point - a record of what a lane
did - mark the line `[unlanded]`; that marker is the reader-visible form, and a grep finds
it. The guard judges added lines only.

**A citation into the tree is an anchor or a quoted line, never a bare line number.**
A number rots the moment anything above it moves: one relocation makes every citation
below it stale at once. Cite a heading anchor, a question anchor, a function name or the
quoted line. A **negative claim carries its command and its scope**: `rg 'x'
<where>` returning nothing is evidence; "x is not in the tree" is not.

**Name the file; a directory check skips what is hidden.** `uvx vantage-check <dir>` skips
every entry whose name starts with `.` as it walks (`src/core/discover.ts`, `walk()`), so a
green there says nothing about a document under a hidden subdirectory - name the file, and
keep a positive control at the real repo-relative path.

**A letter-suffixed section is referenced by a labelled link, never a section sign.** Measured on
`vantage-check` 0.10.0 against a document holding both `## 4.` and `## 4a.`: a section sign before
a letter is read as the plain number, so every section-sign spelling is refused and only the
labelled link is accepted.

```text
§4a                                           rejected: read as §4, refused as unlinked
[§4a](#4a-the-letter-suffixed-section)        rejected: §4 compared to the plain #4 heading
[§4](#4a-the-letter-suffixed-section)         rejected: same finding, same reason
[Section 4a](#4a-the-letter-suffixed-section) accepted - the only spelling that works
```

That is the external checker's behaviour rather than a house preference, so a letter-suffixed
section gets the labelled link, and a section-sign label is written only for a plain-numbered
section. The collision is what bites: with no plain `#4` heading in the document the section-sign
form passes, so a green document breaks when it later gains a `4`.

