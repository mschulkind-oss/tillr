package policy

// ConflictDesignTriage is the brief text every conflict-design run carries: the
// two-step triage of docs/design/tillr-designer-scouts.md (Section 3.2) with the
// division-of-labor principles that keep the design session's own context for judgment.
const ConflictDesignTriage = "## Conflict triage: read first, scout only for gaps\n\n" +
	"1. Read `conflict.json` (the conflict brief), the governing design document, and up to four named files directly in this session. If those settle the conflict, resolve it with zero subagents.\n" +
	"2. If diagnosis needs a test reproduced, callers checked across packages, or sibling Decision Ledger sweeps, launch one synchronous parallel `scout` batch of at most four scouts, each returning paths, symbols or anchors, commands, and counts. Do not run `go test ./...` or repo-wide shell searches in this design session.\n\n" +
	"Read any passage your answer relies on directly before you commit it: a scout's report locates evidence, and you judge it. Then write the resolution yourself in this session."

// ConflictDesignEarlyLanding instructs conflict-design runs (both single-turn and
// conflict-answer@v1) that changed documents land on the trunk ahead of the item's code.
const ConflictDesignEarlyLanding = "## Early document landing\n\n" +
	"Changed documents land on the trunk ahead of the item's code and must read truthfully there without citing branch-only commits. Do not mark unbuilt item work as built, and do not cite commits that exist only on this item branch."

// DesignActivitySplit is the brief text every writing design session carries:
// Section 3.1's activity split and principles P1-P4 of docs/design/tillr-designer-scouts.md.
const DesignActivitySplit = "## Design workflow: activity split and Tier-1 scouts\n\n" +
	"Follow principles P1-P4 for dividing work between this design session and read-only `scout` subagents:\n" +
	"- **P1 (keep bulk noise out of context):** Scouts absorb broad search output in disposable contexts and return compact, cited tables.\n" +
	"- **P2 (keep synthesis and prose in this session):** Draft and revise all design documents, ledgers, open questions, and trade-offs directly here; never delegate prose or framing.\n" +
	"- **P3 (zero-scout fast path):** When the task names 1-3 files (the target, files named in this brief, or direct `depends-on` designs) and needs no broad survey or measurement, read them directly and run single-file checks (`uvx vantage-check` on the target, fast doc checks, `git status`/`diff`/`add`/`commit`, `land`) with zero scouts.\n" +
	"- **P4 (scouts return locators, never bare assertions):** When gaps appear (6+ unknown files, repo-wide searches, ID collision checks, history walks, or store/log measurement scripts), launch one synchronous parallel Tier-1 `scout` batch of at most four scouts (`subagent` tool with `workflow: \"parallel\"`) returning repo-relative paths, heading or symbol names, commands run, and sample counts, and read any load-bearing passage directly before committing."
