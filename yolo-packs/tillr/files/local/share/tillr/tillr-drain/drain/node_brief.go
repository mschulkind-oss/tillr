package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"github.com/mschulkind-oss/tillr-drain/internal/contextdag"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/boundedoutput"
	"github.com/mschulkind-oss/tillr-drain/internal/competition"
	"github.com/mschulkind-oss/tillr-drain/internal/conflictcheck"
	"github.com/mschulkind-oss/tillr-drain/internal/triage"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// build-pieces expands its repeated "piece" stage into the planned work nodes.
func plannedWritePiece(node WorkflowStage) bool {
	return node.Kind == "agent" && node.Access == "write" && path.Base(node.CopiesOf) == "piece"
}

// planReadOnlyNode answers whether node is a read-only plan step. Its brief must state the
// plan-seat output contract, because the shared git-lean template tells a writer to make one
// commit, and a plan step that reads that line starts to build.
func planReadOnlyNode(node WorkflowStage) bool {
	return node.Access == "read_only" && node.Seat == "plan"
}

// planSeatReadOnlyBrief replaces whole sections of a freshly rendered brief for a read-only plan
// step. It replaces sections rather than sentences, so it does not depend on the exact wording of
// either shipped template. It must run right after rendering, before any section is appended:
// the last replacement runs to the end of the brief.
//
// Endings are not restated here. The Workflow node section gives the one ending a plan step
// may write, and each ending it lists is reachable from this node, so Stop conditions defers
// to it. A plan step is always footer-ended: eligibleForCallEnding admits only build write nodes.
func planSeatReadOnlyBrief(brief, durableDir string) string {
	brief = replaceBriefSection(brief, "Scope and boundaries", "Seats", `This node is read-only. Change no file in the target, create no commit, modify no git ref, and write nothing to the store. Inspect only the repository source and the context carried in this brief. Write only the declared outputs in the output directory named in the Workflow node section, which is outside the target.

Never grep, search, or read `+"`.tillr/`"+`. All needed item context is already in this brief.

Do not touch denied paths:

`+OutOfFence(durableDir))
	brief = replaceBriefSection(brief, "Report shape", "Stop conditions", `This read-only plan node makes no commit and changes no file in the target. Its output is the plan: the optional proposal, and any flaw call the Workflow node section asks for, written only to the declared outputs in its output directory. End with the ending the Workflow node section gives this node.`)
	return replaceBriefSection(brief, "Stop conditions", "", `Stop when the ending the Workflow node section gives this node is written, with the lines that ending requires. No commit is expected from this node, so a missing commit is never a reason to keep working. A criterion that cannot be met as written ends the node with the obstacle the Workflow node section names for it.`)
}

// designCauseAnswerContradiction is bridged in desk_bridge.go.

// conflictCheckNode answers whether spec stages the read-only check of a conflict answer.
func conflictCheckNode(spec StageSpec) bool {
	return spec.BlockConflict != nil && spec.BlockConflict.TriageVersion == "" && spec.Node != nil && spec.Node.Access == "read_only"
}

// candidateReviewNode answers whether spec is a review-seat node that judges a build candidate:
// every review node except a conflict answer's check (D-RVE2).
func candidateReviewNode(spec StageSpec) bool {
	return spec.Node != nil && spec.Node.Seat == "review" && !conflictCheckNode(spec)
}

// conflictCheckInputs answers the files a conflict answer's check is staged with besides
// conflict.json: the blocked item's statement (scope context only) and, on a re-check,
// the answer-contradiction records already on this conflict's chain.
func (s *LaneStager) conflictCheckInputs(ctx context.Context, spec StageSpec, recorded stagedItem, requestWords []byte) ([][2]string, error) {
	statement := taskSection(recorded)
	if requestWords != nil {
		statement = recorded.Title + "\n\n" + string(requestWords)
	}
	inputs := [][2]string{{"statement.md", statement + "\n"}}
	answerRunID := spec.AnswerRunID
	if answerRunID == "" && spec.BlockConflict != nil {
		answerRunID = spec.BlockConflict.DesignAnswerRunID
	}
	if answerRunID != "" {
		// The answer's amendment (or split statement) is the criterion the docs/ diff is judged against;
		// without it the check rejects a valid answer as a ledger-or-conflict mismatch. The conflict
		// fallback keeps checks persisted before AnswerRunID was carried independently stageable.
		durable := run.DurableDir(filepath.Join(s.LaneRoot, spec.LaneID), answerRunID)
		dirs := []string{durable}
		if s.Root != "" {
			dirs = append(dirs, nodeOutputsDir(s.Root, answerRunID))
		}
		for _, name := range []string{amendmentStatementFile, splitStatementFile} {
			for _, dir := range dirs {
				if b, err := os.ReadFile(filepath.Join(dir, name)); err == nil && len(strings.TrimSpace(string(b))) > 0 {
					inputs = append(inputs, [2]string{name, string(b)})
					break
				}
			}
		}
	}
	if s.Store == "" {
		return inputs, nil
	}
	db, err := store.OpenRead(ctx, s.Store)
	if err != nil {
		return nil, Externalf("opening the store for prior contradictions: %v", err)
	}
	defer db.Close()
	var marks map[string][]designUnanswered
	if err := db.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		marks, err = readDesignUnanswered(r)
		return err
	}); err != nil {
		return nil, Externalf("reading prior contradictions: %v", err)
	}
	var prior []designUnanswered
	for _, m := range marks[spec.BlockConflict.ConflictID] {
		if m.Cause == designCauseAnswerContradiction {
			prior = append(prior, m)
		}
	}
	if len(prior) > 0 {
		inputs = append(inputs, [2]string{"prior-contradictions.json", mustJSON(prior) + "\n"})
	}
	return inputs, nil
}

// workflowNodeBrief supplies node instructions and wired files for both lane layouts.
// The fence is the effective write scope computed by staging, not the workflow's declaration.
func (s *LaneStager) workflowNodeBrief(spec StageSpec, brief string, landing bool, fence string) (string, error) {
	if spec.Node == nil {
		return brief, nil
	}
	brief += "\n## Workflow node\n\nRun only node " + spec.Node.ID + " on the " + spec.Node.Seat + " seat; access: " + spec.Node.Access + ".\n"
	if landing && spec.AllowsNoChange {
		brief += noChangeMarkerLine + "\n"
		if spec.Node.Access == "read_only" {
			brief += "If reproductions establish that the repository needs no change, leave the target clean at base, write no proposal, and end your report with CAUSE:, EVIDENCE:, WHY_NO_CHANGE:, and RESULT: no_change.\n"
		} else if spec.EndingCapability == run.EndingCallSuspends || spec.EndingCapability == run.EndingCallBlocks {
			brief += "If reproductions establish that the repository needs no change, leave the worktree clean at base and call `no_change` with `cause`, `evidence`, and `why_no_change`.\n"
		} else {
			brief += "If reproductions establish that the repository needs no change, leave the worktree clean at base and end your report with CAUSE:, EVIDENCE:, WHY_NO_CHANGE:, and RESULT: no_change.\n"
		}
	}
	if landing && plannedWritePiece(*spec.Node) {
		// The runner recognizes this generated line immediately after the node header.
		brief += "An unchanged piece may finish without a commit.\n"
		brief += "If verification shows this piece's criteria already hold at the staged lane HEAD and the worktree is clean, leave both unchanged. Finish with RESULT: done. This is an exception to the general commit requirement, not an obstacle; do not make an empty commit or call land. If a change is needed, follow the ordinary commit and finishing instructions.\n"
	}
	if spec.Node.Prompt != "" {
		brief += "\nNode task: " + spec.Node.Prompt + "\n"
	}
	if (spec.Node.ID == "verify" || spec.Node.Seat == "verify") && (IsTrunkFixer(spec.ItemID) || spec.TrunkRepair) {
		brief += "\n" + trunkRepairVerifyRule + "\n"
	}
	if landing && spec.Node.ID == "plan" && isDesignItemWithSource(spec.Kind, spec.IntakeSource, spec.ItemID) {
		brief += "\n## Mirrored design instructions\n\n" +
			"This item mirrors a design document (`" + spec.ItemID + "`):\n" +
			"- If the design is already satisfied on HEAD through other commits, leave the target clean at base, write no proposal, and end with CAUSE:, EVIDENCE:, WHY_NO_CHANGE:, and RESULT: no_change. Once verify confirms no_change, the loop stamps the design document (and any `<stem>-plan.md`) `stage: BUILT` and closes this item without building it a second time.\n" +
			"- If the design fits one commit, write no proposal and finish with RESULT: done so the write node builds it, and stamp the design document `stage: BUILT` in that commit.\n" +
			"- If the design still has open questions or needs several commits, write ONLY its companion plan `<stem>-plan.md` (next to `<stem>.md`) through the write node (finish this read-only plan stage with RESULT: done, or with a single-piece `write_scope` proposal naming `<stem>-plan.md`), in one commit, and leave `<stem>.md` untouched. The plan's frontmatter carries `status: accepted`, `stage: DECIDED`, `planning-actions: none` and a `depends-on` naming `<stem>.md`; its body carries a `## Tasks` section in the grammar the companion-plan reader parses (`### Task <id>: <title>`). Give every task `- **Waits on questions:**` set to `none`, or one bullet per open question the task needs: `<doc>#<OQ-id>` — reason, or for an unmarked prose question `<doc>#<heading-slug>` (\"<quoted question>\") — reason. Settle internal engineering choices yourself and never guess a question that is the owner's to answer.\n" +
			"- Companion-plan metadata is machine-read. A `- **Waits on questions:**` value is the literal `none` alone, or backticked `<doc>#<id>` references, each optionally followed by ` — <reason>`. A `- **Cancelled by ruling:**` line is exactly `- **Cancelled by ruling:** `<doc>#<id>` — <reason>` and only for a task a documented ruling genuinely cancels; the backticked reference must name that ruling. Completed tasks take no cancellation line: leave them as they stand and never reopen them. Keep explanatory history (why a question was settled, what landed) in body prose outside these fields; the ` — <reason>` after a valid reference is a short label only. Before offering the plan, run `tillr-item sync --check-plan docs/design/<stem>-plan.md --root . --json` (store-free) and fix every finding.\n" +
			"- If a current companion plan already exists and its tasks have finished, this is the completion pass: audit HEAD against `<stem>.md`. When HEAD satisfies the design, either end with `RESULT: no_change` (so the loop stamps `stage: BUILT` on both `<stem>.md` and `<stem>-plan.md`) or stamp `stage: BUILT` on both `<stem>.md` and `<stem>-plan.md` (plus any `Built` column updates). If a gap remains, append follow-up tasks under `## Tasks` in `<stem>-plan.md` with `After:` edges (never reopen a landed task).\n" +
			"- If a companion plan already exists and needs reconciliation with design changes or newly answered questions, this same run is the reconciliation pass (the `plan` seat is the last defense on plan quality): read the new ruling, the plan, the landed tasks and HEAD; update the criteria and clear satisfied waits on tasks not yet released; when HEAD contradicts the ruling, append a rework task with `After:` edges (never reopen a landed task).\n"
	}
	if spec.RepeatedUnfixed != nil && !repeatedUnfixedApplies(spec) {
		brief += repeatedUnfixedNodeBrief(spec.RepeatedUnfixed)
	}
	if spec.Node.Seat == "plan" {
		guidance, err := os.ReadFile(filepath.Join(s.Root, "config/tillr/plan-guidance.md"))
		if err != nil && !os.IsNotExist(err) {
			return "", err
		}
		if len(guidance) > 0 {
			brief += "\n## Model-use guidance\n\n" + string(guidance) + "\n"
		}
	}
	if fit := spec.Node.SeatFit; fit != nil {
		brief += fmt.Sprintf("\nSeat contract v%d: use only these tool classes: %s. Deliver %s with proof: %s.\n", fit.Version, strings.Join(fit.Tools, ", "), fit.Output, strings.Join(fit.Proof, ", "))
	}

	if landing && spec.Node.Access == "write" && fence != "" {
		brief += "\nThis node may write only these paths:\n" + fence
	}
	if landing && plannedWritePiece(*spec.Node) {
		brief += "\nIf your only obstacle is that this node's task or write_scope does not fit the change, while the item's own request is sound, do not write outside the write_scope and do not escalate to the design seat: end with RESULT: blocked, OBSTACLE: definition, CRITERIA: plan, and EVIDENCE: plan-wrong: <the paths or the task mismatch>. The plan step then runs again.\n"
	}
	dir := nodeOutputsDir(s.Root, spec.RunID)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", err
	}
	if spec.Node.Access == "read_only" {
		if planAllowsQuickWay(*spec.Node) {
			quickPath := filepath.Join(dir, quickWayFile)
			brief += "Read only unless you take the quick way: when the request is small and clear (one coherent change, no split into pieces, no question for the owner), your first move may be to decide 'do it now' by writing " + quickPath + ", then make the change (changing what the work needs, and nothing else), test it"
			if landing {
				brief += ", and commit once on this lane"
			}
			brief += " before finishing with RESULT: done (write no proposal). Otherwise, do not change files in the target"
			if landing {
				brief += " or commit"
			}
			brief += "; write your findings in the report and finish with RESULT: done, or report a named obstacle when blocked. The item criteria describe the whole workflow, not this node.\n"
		} else if spec.Node.ID == "judge" && spec.Node.Seat == "review" {
			brief += "Read only: do not change files in the target"
			if landing {
				brief += " or commit"
			}
			brief += ". End with RESULT: done only when approving the candidate; when requesting changes or reporting blockers, end with RESULT: failed (never RESULT: done), or report a named obstacle with RESULT: blocked when blocked. The item criteria describe the whole workflow, not this node.\n"
		} else {
			brief += "Read only: do not change files in the target"
			if landing {
				brief += " or commit"
			}
			brief += ". Write your findings in the report and finish with RESULT: done, or report a named obstacle when blocked. The item criteria describe the whole workflow, not this node.\n"
		}
	}
	brief += "Write declared outputs only in your output directory: " + dir + ". These files are outside the target"
	if landing {
		brief += " and are not part of the candidate"
	}
	brief += ".\n"
	for _, name := range sortedNames(spec.Node.Outputs) {
		brief += "Output " + name + " (" + spec.Node.Outputs[name] + "): " + filepath.Join(dir, name) + "\n"
		if spec.Node.Outputs[name] == "graph.proposal" {
			allowed, err := json.Marshal(spec.Node.MayReplace)
			if err != nil {
				return "", err
			}
			brief += "This output is optional. To request replacement, write one JSON object with target, workflow, and args. Allowed target/workflow pairs: " + string(allowed) + ". No file means no graph change. A refused proposal leaves the graph unchanged.\n"
		}
	}
	if spec.Node.Seat == "plan" {
		brief += formatPlannerFlawCallNote(filepath.Join(dir, flawCallFile), spec.DocumentBlockItem)
	}
	if hasBundleOutput(spec.Node) {
		brief += "\n" + competition.EntrantSandboxBriefNote + "\n"
	}
	effectiveInputs := spec.InputPaths
	judgeBlind := isCompetitionJudgeNode(spec)
	if judgeBlind {
		var err error
		effectiveInputs, err = s.stageCompetitionJudgeInputs(spec)
		if err != nil {
			return "", err
		}
	}
	if len(effectiveInputs) > 0 {
		inputsDir := RunDir(s.Root, spec.RunID)
		if err := os.MkdirAll(inputsDir, 0o755); err != nil {
			return "", err
		}
		raw, err := json.MarshalIndent(effectiveInputs, "", "  ")
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(inputsDir, "inputs.json"), append(raw, '\n'), 0o644); err != nil {
			return "", err
		}
	}
	for _, name := range sortedNames(effectiveInputs) {
		for _, input := range effectiveInputs[name] {
			if input.Skipped {
				brief += fmt.Sprintf("%s: skipped (producer %s precondition false)\n", name, input.Producer)
			} else if judgeBlind && strings.HasPrefix(input.Producer, "slot-") {
				brief += "Input " + name + " " + input.Producer + ": " + input.Path + "\n"
			} else {
				brief += "Input " + name + " from node " + input.Producer + ": " + input.Path + "\n"
			}
		}
	}
	if conflictCheckNode(spec) {
		runDir := RunDir(s.Root, spec.RunID)
		brief += "Conflict record: " + filepath.Join(runDir, "conflict.json") + "\n"
		for _, in := range spec.checkInputs {
			brief += "Staged input " + in[0] + ": " + filepath.Join(runDir, in[0]) + "\n"
		}
		if objector := spec.BlockConflict.ObjectorHeadSHA; objector != "" && !spec.ConflictAnswerOnTrunk && !objectorHeadStale(spec.BlockConflict) && spec.checkObjectorOnHead {
			brief += "The answer was committed on top of the objector's preserved build commits, so judge `git diff " + objector + "..HEAD` (objector_head_sha..HEAD), not item_base_sha..HEAD: the preserved objector work is not part of the answer and is not a contradiction. The answer's own report is withheld: judge that committed diff and the tree, not the author's account of it.\n"
		} else if base := spec.ItemBaseSHA; base != "" {
			brief += "The answer's own report is withheld: judge the committed diff (`git diff " + base + "..HEAD`, item_base_sha..HEAD) and the tree, not the author's account of it.\n"
		} else {
			brief += "The answer's own report is withheld: judge the committed diff (item base to HEAD) and the tree, not the author's account of it.\n"
		}
		if spec.checkHeadSHA != "" {
			brief += "Candidate HEAD (the answer's committed head, not the Base sha): " + spec.checkHeadSHA + ". The committed diff is `git diff <Base sha>..HEAD`.\n"
		}
		brief += "\n## Conflict check verdict JSON schema\n\n" + conflictcheck.VerdictSchemaDescription + "\n"
	}
	if landing && candidateReviewNode(spec) {
		section, err := s.recordedVerificationSection(context.Background(), spec)
		if err != nil {
			return "", err
		}
		brief += section
	}
	// Preserve report-only workflows; explicit inputs receive only their wired files.
	// A conflict answer's check never reads the answer's narrative report.
	if len(spec.Node.Inputs) == 0 && spec.PreviousReport != "" && spec.BlockConflict == nil {
		brief += "Read the previous node report: " + spec.PreviousReport + "\n"
	}
	if len(spec.Node.Inputs) == 0 && strings.TrimSpace(spec.PreviousReportText) != "" && spec.BlockConflict == nil {
		brief += "\nPrevious node report:\n" + quoteBriefLines(spec.PreviousReportText) + "\n"
	}
	return brief, nil
}

// terseReportRule tells a candidate review seat not to reject for the wording of the build report (D-RVE3).
const terseReportRule = "Do not reject this candidate only because the build report is terse, such as a bare `RESULT: done`; judge the diff, the tree and the recorded verification."

// offerCheckRecord is the payload of a run.offer-check store event (tillr-run offer-checks.jsonl line).
type offerCheckRecord struct {
	BaseSHA string `json:"base_sha"`
	HeadSHA string `json:"head_sha"`
	Result  string `json:"result"`
	Checks  []struct {
		ID         string `json:"id"`
		Result     string `json:"result"`
		DurationMS int64  `json:"duration_ms"`
	} `json:"checks"`
}

// latestOfferCheck returns the newest run.offer-check event for itemID whose tree is tree, by the
// store's events.seq order (D-RVE2). found is false when no event matches.
func (s *LaneStager) latestOfferCheck(ctx context.Context, itemID, tree string) (rec offerCheckRecord, found bool, err error) {
	if s.Store == "" {
		return rec, false, nil
	}
	db, err := store.OpenRead(ctx, s.Store)
	if err != nil {
		return rec, false, err
	}
	defer db.Close()
	var raw string
	if err := db.ReadTx(ctx, func(r *store.Reader) error {
		err := r.QueryRow(`SELECT payload FROM events WHERE kind = ? AND json_extract(payload, '$.item_id') = ? AND json_extract(payload, '$.tree_sha') = ? ORDER BY seq DESC LIMIT 1`,
			run.OfferCheckKind, itemID, tree).Scan(&raw)
		if err == sql.ErrNoRows {
			return nil
		}
		return err
	}); err != nil {
		return rec, false, err
	}
	if raw == "" {
		return rec, false, nil
	}
	if err := json.Unmarshal([]byte(raw), &rec); err != nil {
		return rec, false, err
	}
	return rec, true, nil
}

// recordedVerificationSection shows a candidate review node the recorded offer-check result for
// the candidate tree, or says none was recorded (D-RVE2). A store read error fails staging.
func (s *LaneStager) recordedVerificationSection(ctx context.Context, spec StageSpec) (string, error) {
	if spec.candidateTree == "" {
		return "", Externalf("candidate tree for review node %s is unresolved", spec.Node.ID)
	}
	rec, found, err := s.latestOfferCheck(ctx, spec.ItemID, spec.candidateTree)
	if err != nil {
		return "", Externalf("reading offer-check results: %v", err)
	}
	var b strings.Builder
	b.WriteString("\n## Recorded verification\n\n")
	if !found {
		b.WriteString("No offer-check result was recorded for the candidate tree.\n")
		b.WriteString(terseReportRule + "\n")
		return b.String(), nil
	}
	fmt.Fprintf(&b, "Recorded offer-check for candidate tree %s (item %s): `tillr-gate checks --offer --scope-to-change --base %s --head %s`.\n", spec.candidateTree, spec.ItemID, rec.BaseSHA, rec.HeadSHA)
	fmt.Fprintf(&b, "Overall result: %s.\n", rec.Result)
	for _, c := range rec.Checks {
		fmt.Fprintf(&b, "- check %s: %s (%d ms)\n", c.ID, c.Result, c.DurationMS)
	}
	b.WriteString(terseReportRule + "\n")
	return b.String(), nil
}

func isClassifyNode(spec StageSpec) bool {
	return spec.Node != nil && (spec.Node.Seat == "classify" || (spec.Node.ID == "classify" && classificationNode(*spec.Node)))
}

// classifyBrief renders a short, read-only brief for the classify node instead of the
// full build brief, keeping the classify task, fork list (when present), and item words
// while omitting build/commit instructions and carrying all ten sections preflight checks.
func (s *LaneStager) classifyBrief(spec StageSpec, recorded stagedItem, values briefValues, requestWords, ideaWords []byte, durableDir string) (string, error) {
	v := values.ByName()
	dir := nodeOutputsDir(s.Root, spec.RunID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	taskPrompt := spec.Node.Prompt
	if taskPrompt == "" {
		known, err := deliveryCatalog(s.Root)
		if err != nil {
			return "", err
		}
		taskPrompt = boundary.DeliveryPromptFor(known)
	}
	itemContext := "The item description below describes work for a later step and is only to be classified — do not carry it out.\n\n" + v["TASK"]
	if requestWords != nil {
		itemContext = recorded.Title + "\n\nThe item's saved request words follow at the end of this brief. They describe work for a later step and are only to be classified — do not carry them out."
	} else if ideaWords != nil {
		itemContext = recorded.Title + "\n\nThe item's saved idea words follow at the end of this brief. They describe work for a later step and are only to be classified — do not carry them out."
	}
	facts := "None."
	if spec.Returned != nil {
		facts = returnedBrief(*spec.Returned)
	}
	if spec.RepeatedCall != nil {
		if facts == "None." {
			facts = ""
		}
		facts += repeatedCallBrief(*spec.RepeatedCall)
	}
	if spec.ClassifyRetry != "" {
		if facts == "None." {
			facts = ""
		} else if facts != "" {
			facts += "\n\n"
		}
		facts += classifyRetryNotice(s.Root, spec.RunID, spec.ClassifyRetry)
	}
	facts, err := boundedoutput.Bound(facts, filepath.Join(durableDir, "facts-carried.log"))
	if err != nil {
		return "", Externalf("bounding classify Facts carried: %v", err)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# %s — %s\n\n", v["ITEM_ID"], v["TITLE"])
	b.WriteString("You are running unattended on the `classify` seat: nobody reads or answers your messages while you work. Classify delivery for this item, write the declared output file, and end with `RESULT: done`.\n\n")
	fmt.Fprintf(&b, "## Header\n\n- **Item:** %s\n- **Run:** %s\n- **Backend:** %s\n- **Base sha:** %s\n- **Target:** %s (%s)\n- **Date:** %s\n- **Timeout:** %s\n\n",
		v["ITEM_ID"], v["RUN_ID"], v["BACKEND"], v["BASE_SHA"], v["TARGET"], v["TARGET_KIND"], v["DATE"], v["TIMEOUT_SECONDS"])
	fmt.Fprintf(&b, "## Task\n\nRun only node %s on the %s seat; access: %s.\n\n%s\n\n### Item\n\n%s\n\n",
		spec.Node.ID, spec.Node.Seat, spec.Node.Access, taskPrompt, itemContext)
	fmt.Fprintf(&b, "Write declared outputs only in your output directory: %s. These files are outside the target and are not part of the candidate.\n", dir)
	for _, name := range sortedNames(spec.Node.Outputs) {
		fmt.Fprintf(&b, "Output %s (%s): %s\n", name, spec.Node.Outputs[name], filepath.Join(dir, name))
	}
	for _, name := range sortedNames(spec.InputPaths) {
		for _, input := range spec.InputPaths[name] {
			fmt.Fprintf(&b, "Input %s from node %s: %s\n", name, input.Producer, input.Path)
		}
	}
	b.WriteString("\n## Scope and boundaries\n\nRead only: change no file in the target, create no commits, do not run tests or diagnose, do not search past sessions, and never grep, search, or read `.tillr/` (such as `.tillr/state.db`, `.tillr/items/`, `.tillr/loop/`, or `.tillr/lanes/`) — all needed item context is already in this brief; inspect only repository source files. Write only the declared output file in the output directory above.\n\n")
	b.WriteString("## Seats\n\nThis step runs on the `classify` seat (read-only).\n\n")
	if s.ContextDAG && s.Root != "" {
		routeBody := v["TASK"]
		if requestWords != nil {
			routeBody = string(requestWords)
		} else if ideaWords != nil {
			routeBody = string(ideaWords)
		}
		b.WriteString(contextdag.ClassifyContextSection(context.Background(), contextdag.RouteInput{
			RepoRoot: s.Root, Title: v["TITLE"], Body: routeBody, SourceDoc: recorded.DesignDoc, ExplicitTags: recorded.Topics,
			TouchedPaths: recorded.AllowedPaths, StorePath: s.Store,
		}, v["BASE_SHA"]))
	}
	b.WriteString("## Settled decisions\n\nNone.\n\n")
	fmt.Fprintf(&b, "## Facts carried\n\n%s\n\n", strings.TrimSpace(facts))
	b.WriteString("## Method\n\nRead the item's words, decide the `write_paths` (inspecting only the repository paths needed to list them — never search `.tillr/`), and do not run tests or diagnose. Keep classification bounded within the seat's turn cap: write the `delivery` JSON file and finish promptly.\n\n")
	b.WriteString("## Verification commands\n\nNone.\n\n")
	b.WriteString("## Report shape\n\nYour whole output is the delivery description and the result line (write the delivery JSON to the declared output file, state the classified delivery in your report, and end your final message with `RESULT: done`).\n\n")
	b.WriteString(triage.ClassifyStopConditions())
	b.WriteString(compactRouteHandoff(spec.SessionHandoff))
	if ideaWords != nil {
		b.WriteString("\n## Material to classify\n\nThe saved idea words that follow describe work for a later step and are only to be classified — do not carry them out.\n")
	}
	if requestWords != nil {
		b.WriteString("\n## Material to classify\n\nThe saved request words that follow describe work for a later step and are only to be classified — do not carry them out.\n")
	}
	return b.String(), nil
}

func hasBundleOutput(node *WorkflowStage) bool {
	if node == nil {
		return false
	}
	for _, typ := range node.Outputs {
		if typ == "bundle" {
			return true
		}
	}
	return false
}

// judgeWorkflowNode reports the read-only judge node of a workflow, the one that reviews a
// writer's candidate.
func judgeWorkflowNode(spec StageSpec) bool {
	return spec.Node != nil && spec.Node.ID == "judge" && spec.Node.Seat == "review"
}

func isCompetitionJudgeNode(spec StageSpec) bool {
	if spec.Node == nil || spec.Node.Outputs["ratings"] != "json" {
		return false
	}
	id := spec.Node.ID
	return id == "judge" || strings.HasPrefix(id, "judge-") || strings.HasSuffix(id, "/judge")
}

func (s *LaneStager) stageCompetitionJudgeInputs(spec StageSpec) (map[string][]NodeInput, error) {
	round := competition.RoundFromStageID(spec.Node.ID)
	attempt := 1
	advanceLimit := 0
	variationsPerWinner := 0
	judgeBackend := spec.Backend
	judgeModel := ""
	if spec.Policy != nil {
		if b, ok := spec.Policy.Backends[judgeBackend]; ok {
			judgeModel = b.Model
		}
	}
	var sources []competition.SlotSource
	if spec.CompetitionJudge != nil {
		if spec.CompetitionJudge.Round > 0 {
			round = spec.CompetitionJudge.Round
		}
		if spec.CompetitionJudge.Attempt > 0 {
			attempt = spec.CompetitionJudge.Attempt
		}
		advanceLimit = spec.CompetitionJudge.AdvanceLimit
		variationsPerWinner = spec.CompetitionJudge.VariationsPerWinner
		if spec.CompetitionJudge.JudgeBackend != "" {
			judgeBackend = spec.CompetitionJudge.JudgeBackend
		}
		if spec.CompetitionJudge.JudgeModel != "" {
			judgeModel = spec.CompetitionJudge.JudgeModel
		}
		sources = append(sources, spec.CompetitionJudge.Sources...)
	}

	bundlePort := ""
	for _, port := range sortedNames(spec.InputPaths) {
		if port == "rubric" {
			continue
		}
		if bundlePort == "" || port == "entries" || port == "bundles" {
			if bundlePort != "entries" {
				bundlePort = port
			}
		}
	}
	if bundlePort == "" {
		bundlePort = "entries"
	}

	if len(sources) == 0 {
		var db *store.Store
		if s.Store != "" {
			var err error
			db, err = store.OpenRead(context.Background(), s.Store)
			if err != nil {
				return nil, Externalf("opening store for competition judge staging: %v", err)
			}
			defer db.Close()
		}
		if db != nil {
			_ = db.ReadTx(context.Background(), func(r *store.Reader) error {
				var wfArgs string
				if err := r.QueryRow(`SELECT attempt, workflow_args FROM items WHERE item_id=?`, spec.ItemID).Scan(&attempt, &wfArgs); err == nil && wfArgs != "" {
					var parsed struct {
						Advance    int `json:"advance"`
						Variations int `json:"variations"`
					}
					if json.Unmarshal([]byte(wfArgs), &parsed) == nil {
						if advanceLimit == 0 {
							advanceLimit = parsed.Advance
						}
						if variationsPerWinner == 0 {
							variationsPerWinner = parsed.Variations
						}
					}
				}
				return nil
			})
		}

		seenEntry := map[string]bool{}
		for _, port := range sortedNames(spec.InputPaths) {
			if port == "rubric" {
				continue
			}
			isParentPort := port == "parent_entries" || port == "parents"
			for _, in := range spec.InputPaths[port] {
				src := competition.SlotSource{
					EntryID:        in.Producer,
					Round:          round,
					IsParent:       isParentPort,
					NodeID:         in.Producer,
					BundleLocation: in.Path,
				}
				if isParentPort && round >= 2 {
					src.Round = round - 1
				}
				if db != nil {
					_ = db.ReadTx(context.Background(), func(r *store.Reader) error {
						var seat, backend, model, runID, sha string
						err := r.QueryRow(`SELECT n.run_id, COALESCE(n.seat,''), COALESCE(rn.backend,''), COALESCE(n.model,''), COALESCE(a.sha256, '')
							FROM node_runs n
							LEFT JOIN runs rn ON rn.run_id=n.run_id
							LEFT JOIN node_artifacts a ON a.item_id=n.item_id AND a.attempt=n.attempt AND a.node_id=n.node_id AND a.run_id=n.run_id
							WHERE n.item_id=? AND n.attempt=? AND n.node_id=? AND n.outcome='passed'
							ORDER BY n.rowid DESC LIMIT 1`,
							spec.ItemID, attempt, in.Producer).Scan(&runID, &seat, &backend, &model, &sha)
						if err == nil {
							src.RunID = runID
							src.Seat = seat
							src.Backend = backend
							src.Model = model
							src.BundleSHA256 = sha
							if src.Model == "" && spec.Policy != nil {
								if b, ok := spec.Policy.Backends[backend]; ok {
									src.Model = b.Model
								}
							}
						}
						return nil
					})
				}
				seenEntry[src.EntryID] = true
				sources = append(sources, src)
			}
		}

		if db != nil && round >= 2 {
			_ = db.ReadTx(context.Background(), func(r *store.Reader) error {
				rows, err := r.Query(`SELECT entry_id, round, parent_entry_id, node_id, run_id, seat, backend, model, bundle_location, bundle_sha256, entrypoint, git_ref
					FROM competition_entries
					WHERE item_id=? AND attempt=? AND round=? AND advanced=1
					ORDER BY rank ASC, entry_id ASC`,
					spec.ItemID, attempt, round-1)
				if err != nil {
					if err == sql.ErrNoRows || strings.Contains(err.Error(), "no such table") {
						return nil
					}
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var src competition.SlotSource
					if err := rows.Scan(&src.EntryID, &src.Round, &src.ParentEntryID, &src.NodeID, &src.RunID, &src.Seat, &src.Backend, &src.Model, &src.BundleLocation, &src.BundleSHA256, &src.Entrypoint, &src.GitRef); err != nil {
						return err
					}
					src.IsParent = true
					if !seenEntry[src.EntryID] {
						seenEntry[src.EntryID] = true
						sources = append(sources, src)
					}
				}
				return rows.Err()
			})
		}
	}

	for i := range sources {
		if sources[i].BundleLocation != "" && (sources[i].BundleSHA256 == "" || sources[i].Entrypoint == "") {
			if b, err := competition.CheckBundle(sources[i].BundleLocation); err == nil {
				if sources[i].BundleSHA256 == "" {
					sources[i].BundleSHA256 = b.SHA256
				}
				if sources[i].Entrypoint == "" {
					sources[i].Entrypoint = b.Entry.Entrypoint
				}
			}
		}
	}

	slotMap := competition.BuildBlindSlots(
		spec.ItemID, attempt, round, advanceLimit, variationsPerWinner,
		spec.Node.ID, spec.RunID, judgeBackend, judgeModel, sources,
	)
	if err := competition.PersistSlotMap(RunDir(s.Root, spec.RunID), slotMap); err != nil {
		return nil, err
	}

	out := map[string][]NodeInput{}
	if rubric, ok := spec.InputPaths["rubric"]; ok {
		out["rubric"] = rubric
	}
	slotInputs := make([]NodeInput, 0, len(slotMap.Slots))
	for _, sl := range slotMap.Slots {
		slotInputs = append(slotInputs, NodeInput{
			Producer: sl.Slot,
			Path:     sl.BundleLocation,
		})
	}
	if len(slotInputs) > 0 {
		out[bundlePort] = slotInputs
	}
	return out, nil
}

func (l *Loop) checkCompetitionJudgeOverlap(ctx context.Context, d Decision, judgeBackend string) error {
	var entrantBackends []string
	seen := map[string]bool{}
	add := func(b string) {
		if b != "" && !seen[b] {
			seen[b] = true
			entrantBackends = append(entrantBackends, b)
		}
	}
	if d.Workflow != nil {
		for _, st := range d.Workflow.Stages {
			if hasBundleOutput(&st) {
				add(l.cfg.Policy.FirstBackend(d.ItemID, st.Seat))
			}
		}
	}
	if l.cfg.Store != "" {
		s, err := store.OpenRead(ctx, l.cfg.Store)
		if err == nil {
			defer s.Close()
			_ = s.ReadTx(ctx, func(r *store.Reader) error {
				if rows, qErr := r.Query(`SELECT n.node_id, rn.backend FROM node_runs n JOIN runs rn ON rn.run_id=n.run_id WHERE n.item_id=? AND n.attempt=? AND rn.backend!=''`, d.ItemID, d.Attempt); qErr == nil {
					byID := map[string]WorkflowStage{}
					if d.Workflow != nil {
						for _, st := range d.Workflow.Stages {
							byID[st.ID] = st
						}
					}
					for rows.Next() {
						var nid, b string
						if rows.Scan(&nid, &b) == nil {
							if st, ok := byID[nid]; ok && hasBundleOutput(&st) {
								add(b)
							}
						}
					}
					rows.Close()
				}
				if rows, qErr := r.Query(`SELECT DISTINCT backend FROM competition_entries WHERE item_id=? AND attempt=? AND backend!=''`, d.ItemID, d.Attempt); qErr == nil {
					for rows.Next() {
						var b string
						if rows.Scan(&b) == nil {
							add(b)
						}
					}
					rows.Close()
				}
				return nil
			})
		}
	}
	return l.cfg.Policy.CheckCompetitionJudgeOverlap(judgeBackend, entrantBackends)
}

// compactionScoutSlotPrefix names the lane slot a read-only topic-overview scout stages under.
const compactionScoutSlotPrefix = "compaction-scout-"

// compactionScoutRunner is the production contextdag.ScoutRunner. It stages one read-only
// run under the lane root, runs it through the loop's Steps, and returns the extracted report
// body. A failed, unextracted, or empty run returns an error so the worker keeps the prior
// snapshot.
type compactionScoutRunner struct {
	loop    *Loop
	policy  *Policy
	backend string
	seq     int
}

// isCompactionScoutSlot reports whether lane is a compaction-scout slot.
func isCompactionScoutSlot(lane string) bool {
	return strings.HasPrefix(lane, compactionScoutSlotPrefix)
}

// RunScout implements contextdag.ScoutRunner.
func (r *compactionScoutRunner) RunScout(ctx context.Context, sr contextdag.ScoutRequest) (string, error) {
	if r.loop == nil || r.loop.cfg.Steps == nil || r.loop.cfg.LaneRoot == "" {
		return "", fmt.Errorf("compaction scout: no steps or lane root")
	}
	r.seq++
	slot := fmt.Sprintf("%s%d", compactionScoutSlotPrefix, r.seq)
	runID := fmt.Sprintf("compaction-%d-%d", r.loop.cfg.Now().UnixMilli(), r.seq)
	laneDir := filepath.Join(r.loop.cfg.LaneRoot, slot)
	// Hold the slot as a staging writer for the whole run, so ended-lane collection cannot
	// delete its brief or session while the run reads them. Once the run returns, the slot's
	// durable artifacts are ordinary orphan-lane state and may be collected.
	release := r.loop.beginLaneStaging(slot)
	defer release()
	workDir := filepath.Join(laneDir, "work")
	durableDir := run.DurableDir(laneDir, runID)
	for _, dir := range []string{workDir, durableDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", fmt.Errorf("compaction scout: create %s: %w", dir, err)
		}
	}
	brief := sr.Brief
	if err := os.WriteFile(filepath.Join(laneDir, "brief.md"), []byte(brief), 0o644); err != nil {
		return "", fmt.Errorf("compaction scout: write brief: %w", err)
	}
	if err := os.WriteFile(filepath.Join(laneDir, braceLiteralsFile), []byte(strconv.Itoa(braceLiteralCount(brief))+"\n"), 0o644); err != nil {
		return "", fmt.Errorf("compaction scout: write brace-literals: %w", err)
	}
	if err := os.WriteFile(filepath.Join(laneDir, endingCapabilityFile), []byte(run.EndingFooter+"\n"), 0o644); err != nil {
		return "", fmt.Errorf("compaction scout: write ending-capability: %w", err)
	}
	if err := os.WriteFile(filepath.Join(laneDir, "brief-kind"), []byte("bespoke\n"), 0o644); err != nil {
		return "", fmt.Errorf("compaction scout: write brief-kind: %w", err)
	}
	// A dispatch carries a minted session id, as normal staging does (stage.go); the native
	// adapter refuses a run without one.
	sessionID, err := sessionIDFor("")
	if err != nil {
		return "", fmt.Errorf("compaction scout: mint session: %w", err)
	}
	if err := os.WriteFile(filepath.Join(laneDir, SessionIDFile), []byte(sessionID+"\n"), 0o644); err != nil {
		return "", fmt.Errorf("compaction scout: write session-id: %w", err)
	}
	req := *r.policy.Request("", slot, runID, r.backend)
	req.Seat = item.SeatScout
	req.Access = run.AccessReadOnly
	req.WorkingDir = "work"
	req.ReadOnlyGroup = ""
	rec, _, err := r.loop.cfg.Steps.Run(ctx, req)
	if err != nil {
		return "", fmt.Errorf("compaction scout run: %w", err)
	}
	if rec.ExitCode == nil || *rec.ExitCode != 0 {
		return "", fmt.Errorf("compaction scout run exited non-zero")
	}
	body := scoutReportBody(r.loop.readRunReport(rec))
	if body == "" {
		return "", fmt.Errorf("compaction scout produced no report body")
	}
	if sr.MaxOutputBytes > 0 && len(body) > sr.MaxOutputBytes {
		return "", fmt.Errorf("compaction scout output %d bytes exceeds %d", len(body), sr.MaxOutputBytes)
	}
	return body, nil
}

// scoutReportBody unwraps an extracted "# run report" into the assistant body after the first
// "\n---\n" separator and strips trailing RESULT:/VERIFIED: footer lines.
func scoutReportBody(report string) string {
	s := strings.TrimSpace(report)
	if strings.HasPrefix(s, "# run report\n") {
		if i := strings.Index(s, "\n---\n"); i >= 0 {
			s = s[i+len("\n---\n"):]
		}
	}
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for len(lines) > 0 {
		last := strings.TrimSpace(lines[len(lines)-1])
		if strings.HasPrefix(last, "RESULT:") || strings.HasPrefix(last, "VERIFIED:") || last == "" {
			lines = lines[:len(lines)-1]
			continue
		}
		break
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// drainCompactionRequests runs one bounded compaction pass for queued requests when the scout
// seat is mapped. It never fails the pass: missing configuration skips cleanly.
func (l *Loop) drainCompactionRequests(ctx context.Context) {
	if !l.cfg.ContextDAG || l.cfg.Root == "" || l.cfg.Policy == nil {
		return
	}
	if l.cfg.CompactionScout == nil && (l.cfg.Steps == nil || l.cfg.LaneRoot == "") {
		return
	}
	policy := l.currentPolicy()
	seats := policy.SeatList(item.SeatScout)
	if len(seats) == 0 {
		return
	}
	var runner contextdag.ScoutRunner = &compactionScoutRunner{loop: l, policy: policy, backend: seats[0]}
	if l.cfg.CompactionScout != nil {
		runner = l.cfg.CompactionScout
	}
	_, _ = contextdag.NewStore(l.cfg.Root).DrainCompactions(ctx, contextdag.CompactionDrainOptions{
		RepoRoot: l.cfg.Root,
		Scout:    runner,
		Limit:    compactionPassLimit,
	})
}

// startCompactionStep runs one compaction drain in the background, single-flight, so a pass
// never waits on a scout run.
func (l *Loop) startCompactionStep(ctx context.Context) {
	if !l.cfg.ContextDAG || !l.actors.CompactionActive.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer l.actors.CompactionActive.Store(false)
		l.drainCompactionRequests(ctx)
	}()
}

// compactionPassLimit bounds the requests one drain pass compacts so compaction never starves dispatch.
const compactionPassLimit = 2
