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
