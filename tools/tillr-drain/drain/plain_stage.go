package drain

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/boundedoutput"
	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

// readDefinition closes the read transaction before staging does any file or process work.
func (s *LaneStager) readDefinition(ctx context.Context) (definition.Definition, error) {
	r, err := store.OpenRead(ctx, s.Store)
	if err != nil {
		return definition.Definition{}, err
	}
	defer r.Close()
	var d definition.Definition
	err = r.ReadTx(ctx, func(reader *store.Reader) error {
		declared, err := definition.ForReader(reader)
		if err == nil {
			d = declared.Parsed
		}
		return err
	})
	return d, err
}

// stagePlain renders the definition's template, then creates an ordinary directory.
// It neither reads a Git base nor derives a fence from the item's paths.
func (s *LaneStager) stagePlain(ctx context.Context, spec StageSpec, def definition.Definition) error {
	if err := checkItemID(spec.ItemID); err != nil {
		return err
	}
	if err := checkLaneID(spec.LaneID); err != nil {
		return err
	}
	if err := checkRunID(spec.RunID); err != nil {
		return err
	}
	workingDir := filepath.Clean(spec.WorkingDir)
	if spec.WorkingDir == "" || filepath.IsAbs(workingDir) || workingDir == ".." || strings.HasPrefix(workingDir, ".."+string(filepath.Separator)) {
		return Usagef("staging %s needs a working_dir inside the lane directory, got %q", spec.RunID, spec.WorkingDir)
	}
	if def.BriefTemplate == "" {
		return Usagef("definition %s needs a brief_template to stage %s", def.Name, spec.RunID)
	}
	template := def.BriefTemplate
	if !filepath.IsAbs(template) {
		rel := filepath.FromSlash(template)
		if s.CharterDir != "" {
			bundleCandidate := filepath.Join(s.CharterDir, rel)
			if _, err := os.Stat(bundleCandidate); err == nil {
				template = bundleCandidate
			}
		}
		if !filepath.IsAbs(template) && template == def.BriefTemplate {
			candidate := filepath.Join(s.Root, rel)
			if _, err := os.Stat(candidate); err == nil {
				template = candidate
			} else if builtinPath, ok, bErr := definition.BuiltinBriefTemplateFile(def.Name); ok && bErr == nil {
				template = builtinPath
			} else {
				template = candidate
			}
		}
	}
	recorded, err := s.readItem(ctx, spec.ItemID)
	if err != nil {
		return err
	}
	if recorded.ItemID == "" {
		return Usagef("staging %s: the store holds no item %q", spec.RunID, spec.ItemID)
	}
	if recorded.Title == "" {
		return ItemContentf(recorded.ItemID, "title", "item %s carries no title: add a title before staging", recorded.ItemID)
	}
	if len(recorded.Criteria) == 0 {
		return ItemContentf(recorded.ItemID, "criteria", "item %s carries no criteria: add criteria before staging", recorded.ItemID)
	}
	criteriaLines := make([]string, len(recorded.Criteria))
	for i, c := range recorded.Criteria {
		criteriaLines[i] = fmt.Sprintf("%d. %s", i+1, c.Text)
	}
	criteria := strings.Join(criteriaLines, "\n")
	laneDir := filepath.Join(s.LaneRoot, spec.LaneID)
	target, err := filepath.Abs(filepath.Join(laneDir, workingDir))
	if err != nil {
		return err
	}
	durableDir, err := filepath.Abs(run.DurableDir(laneDir, spec.RunID))
	if err != nil {
		return err
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	if s.Store != "" {
		if rw, rwErr := requestWordsFor(ctx, s.Store, spec.ItemID); rwErr == nil && rw != nil {
			recorded.FiledRequest = true
		}
		spec.DocumentBlockItem = !recorded.FiledRequest
	}
	settled := "None recorded: the item names no settled decision."
	seat := stagedSeat(recorded, spec)
	if carriesDesignDocumentRule(seat) {
		settled += "\n\n" + DesignDocumentRule
		if recorded.FiledRequest {
			settled += "\n\n" + FiledRequestFlawRule
		}
	}
	if carriesDesignDecisionRule(seat) {
		settled += "\n\n" + DesignDecisionRule
	}
	if carriesDesignProvenanceRule(seat) {
		settled += "\n\n" + DesignProvenanceRule
	}
	if carriesDesignOpenQuestionRule(seat) {
		settled += "\n\n" + DesignOpenQuestionRule
	}
	if carriesDesignCompanionPlanRule(seat) {
		settled += "\n\n" + DesignCompanionPlanRule
	}
	if carriesPlanCompanionSchemaRule(seat) {
		settled += "\n\n" + PlanCompanionSchemaRule
	}
	if seat == "design" && (spec.Node == nil || spec.Node.Access == "write") {
		settled += "\n\n" + policy.DesignActivitySplit
	}
	fixerFacts, fixerCopies, err := s.prepareTrunkFixerFacts(ctx, recorded, spec)
	if err != nil {
		return err
	}
	facts := "None carried: staging read no facts about the task."
	if fixerFacts != "" {
		facts = fixerFacts
	}
	if spec.UnreadFooter != "" {
		note := "The earlier run stopped: " + unreadFooterReason(spec.UnreadFooter) + "."
		if fixerFacts != "" {
			facts = fixerFacts + "\n\n" + note
		} else {
			facts = note
		}
	}
	facts = appendLaneEnvFacts(s.Root, durableDir, facts)
	facts, err = boundedoutput.Bound(facts, filepath.Join(durableDir, "facts-carried.log"))
	if err != nil {
		return Externalf("bounding Facts carried: %v", err)
	}
	values := briefValues{
		{Placeholder: "ITEM_ID", Text: recorded.ItemID, Field: "item_id"},
		{Placeholder: "TITLE", Text: recorded.Title, Field: "title"},
		{Placeholder: "TASK", Text: taskSection(recorded), Field: taskField(recorded)},
		{Placeholder: "CRITERION_1", Text: criteria, Field: "criteria"},
		{Placeholder: "RUN_ID", Text: spec.RunID},
		{Placeholder: "BACKEND", Text: spec.Backend},
		{Placeholder: "SEAT_LINES", Text: seatLines(spec.Policy)},
		{Placeholder: "TARGET", Text: target},
		{Placeholder: "TARGET_KIND", Text: "plain directory"},
		{Placeholder: "DATE", Text: now().UTC().Format("2006-01-02")},
		{Placeholder: "TIMEOUT_SECONDS", Text: wallWords(spec.TimeoutMS)},
		{Placeholder: "DURABLE_DIR", Text: durableDir},
		{Placeholder: "LEFT_UNDONE_RULE", Text: leftUndoneRuleFor(recorded.FiledRequest)},
		{Placeholder: "SETTLED", Text: settled},
		{Placeholder: "FACTS", Text: facts},
		{Placeholder: "METHOD", Text: "The item states no method; the order of work is yours."},
		{Placeholder: "VERIFICATION", Text: "None recorded: run targeted checks for the change."},
	}
	var methodSel workingMethodsSelectResult
	if s.Store != "" {
		taskPaths := extractTaskPathsForMethod(recorded.Title, recorded.BodyRef)
		var methodText string
		methodText, methodSel = selectStageWorkingMethods(ctx, s.Root, s.Store, spec.ItemID, spec.RunID, recorded.AllowedPaths, taskPaths)
		if methodText != "" {
			for i := range values {
				if values[i].Placeholder == "METHOD" {
					values[i].Text += methodText
				}
			}
		}
	}
	brief, err := renderBrief(template, recorded.ItemID, values)
	if err != nil {
		return err
	}
	guidance, err := itemGuidanceBrief(ctx, s.Store, spec.ItemID, "")
	if err != nil {
		return err
	}
	brief += guidance
	brief, err = s.workflowNodeBrief(spec, brief, false, "")
	if err != nil {
		return err
	}
	if spec.SessionHandoff != "" {
		brief += "\n## Compact route handoff\n" + spec.SessionHandoff + "\n"
	}
	sessionID, err := sessionIDFor(spec.SessionID)
	if err != nil {
		return err
	}
	// Refuse a reused Git lane rather than remove its worktree or hide its boundary.
	for _, name := range []string{WorktreeDir, BaseSHAFile, FenceFile, ItemBaseSHAFile, ItemFenceFile, TargetFile, PatchRefFile} {
		if _, err := os.Lstat(filepath.Join(laneDir, name)); err == nil {
			return Usagef("staging %s: plain lane still contains Git layout %s; use a clean lane directory", spec.RunID, name)
		} else if !os.IsNotExist(err) {
			return Externalf("checking plain lane %s: %v", laneDir, err)
		}
	}
	// Check every component inside the lane: a symlink in a nested working_dir
	// must not redirect directory creation or brief writes outside that lane.
	laneAbs, err := filepath.Abs(laneDir)
	if err != nil {
		return err
	}
	for dir := target; ; dir = filepath.Dir(dir) {
		if info, err := os.Lstat(dir); err == nil {
			if !info.IsDir() {
				return Usagef("plain working_dir %s has a non-directory component %s", target, dir)
			}
		} else if !os.IsNotExist(err) {
			return err
		}
		if dir == laneAbs {
			break
		}
	}
	if _, err := os.Lstat(filepath.Join(target, ".git")); err == nil {
		return Usagef("plain working_dir %s contains Git metadata", target)
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(target, 0755); err != nil {
		return Externalf("creating plain working_dir %s: %v", target, err)
	}
	metadataDir := laneDir
	if spec.Isolated {
		metadataDir = run.NodeDir(laneDir, spec.RunID)
	}
	for _, copyFile := range fixerCopies {
		if err := os.MkdirAll(filepath.Dir(copyFile.Path), 0o755); err != nil {
			return Externalf("creating fixer log directory %s: %v", filepath.Dir(copyFile.Path), err)
		}
		if err := os.WriteFile(copyFile.Path, copyFile.Body, 0o644); err != nil {
			return Externalf("writing fixer log %s: %v", copyFile.Path, err)
		}
	}
	for _, dir := range []string{metadataDir, RunDir(s.Root, spec.RunID)} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
		for name, body := range map[string]string{BriefFile: brief, SessionIDFile: sessionID + "\n", endingCapabilityFile: run.EndingFooter + "\n", braceLiteralsFile: strconv.Itoa(braceLiteralCount(brief)) + "\n"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0644); err != nil {
				return Externalf("writing %s: %v", name, err)
			}
		}
	}
	if s.Store != "" {
		recordStageWorkingMethodDeliveries(ctx, s.Store, spec.RunID, spec.ItemID, methodSel, now())
	}
	return s.indexLaneDir(ctx, spec.LaneID, spec.ItemID, laneDir, now())
}
