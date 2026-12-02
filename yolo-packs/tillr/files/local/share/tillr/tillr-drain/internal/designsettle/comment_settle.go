package designsettle

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/mschulkind-oss/tillr/docquestions"
	"github.com/mschulkind-oss/tillr/vantage"
)

const NeedsHelpFile = "needs_help.json"

// NeedsHelpSpec is the optional artifact written by a comment turn at
// <lane-dir>/scratch/<run-id>/needs_help.json for a 🔒 question.
type NeedsHelpSpec struct {
	Kind         string   `json:"kind"`
	QuestionID   string   `json:"question_id"`
	Title        string   `json:"title"`
	Prompt       string   `json:"prompt"`
	AllowedPaths []string `json:"allowed_paths,omitempty"`
}

// CommentReplySummary carries one comment reply's id and summary text for
// Outcome 1 / Outcome 2 disclosure verification.
type CommentReplySummary struct {
	ID      string
	Summary string
}

// CommentOutcome describes the settled binary outcome of a comment batch on a
// non-built, non-retired design document.
type CommentOutcome struct {
	Outcome     int // 0 = skipped (non-staged / built / retired), 1 = Outcome 1, 2 = Outcome 2
	Mover       string
	MoverTarget string
	NeedsHelp   *NeedsHelpSpec
	Unanswered  []vantage.Question
	PlanStage   string
	PlanCurrent bool
}

var (
	planStampRe = regexp.MustCompile("\\*\\*Design stamped at:\\*\\*\\s*`?([0-9a-f]{40})`?")
	slugRunRe   = regexp.MustCompile(`[^a-z0-9]+`)
)

// CompanionSlug returns the id stem of a design document (without docs/, design/, or .md).
func CompanionSlug(docPath string) string {
	slug := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(docPath)), "docs/")
	slug = strings.TrimPrefix(slug, "design/")
	slug = strings.TrimSuffix(slug, ".md")
	return strings.Trim(slugRunRe.ReplaceAllString(strings.ToLower(slug), "-"), "-")
}

// DesignItemID returns the item-design-<slug> ID matching tillr-item's designItemID.
func DesignItemID(docPath string) string {
	slug := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(docPath)), "docs/")
	slug = strings.TrimSuffix(slug, ".md")
	slug = strings.Trim(slugRunRe.ReplaceAllString(strings.ToLower(slug), "-"), "-")
	return "item-design-" + slug
}

// NeedsHelpItemID returns the deterministic deduplicated item ID for a
// (document, question_id, kind) needs_help prerequisite request.
func NeedsHelpItemID(docPath, questionID, kind string) string {
	slug := CompanionSlug(docPath)
	if slug == "" {
		slug = "design"
	}
	h := sha256.Sum256([]byte(filepath.ToSlash(filepath.Clean(docPath)) + "\x00" + strings.ToUpper(strings.TrimSpace(questionID)) + "\x00" + strings.ToLower(strings.TrimSpace(kind))))
	return "item-help-" + slug + "-" + hex.EncodeToString(h[:4])
}

// ValidateCommentSettlement enforces binary comment settlement (Outcome 1 vs Outcome 2)
// on a non-built, non-retired design document, including stage/status/directive alignment,
// reply-disclosure checks, mover determination, and needs_help.json validation.
func ValidateCommentSettlement(ctx context.Context, rootDir, docPath, headSHA string, replies []CommentReplySummary, durableDir string, questionsCmd []string, preloaded *vantage.VantageIndex, git GitRunner) (CommentOutcome, string, error) {
	docPath = filepath.ToSlash(filepath.Clean(docPath))
	if docPath == "" || docPath == "." || !strings.HasSuffix(docPath, ".md") || strings.HasSuffix(docPath, "-plan.md") {
		return CommentOutcome{}, "", nil
	}
	docContent, err := readCandidateFile(ctx, rootDir, headSHA, docPath, git)
	if err != nil {
		return CommentOutcome{}, "", err
	}
	fmStage, fmStatus, hasStage := parseFrontmatterStageAndStatus(docContent)
	if !hasStage {
		return CommentOutcome{}, "", nil
	}

	var idx vantage.VantageIndex
	if preloaded != nil {
		idx = *preloaded
	} else if len(questionsCmd) > 0 {
		idx = vantage.ReadVantageIndex(ctx, rootDir, questionsCmd)
	} else {
		idx = docquestions.ReadTree(rootDir)
	}

	role, err := idx.StageRole(docPath)
	if err != nil {
		return CommentOutcome{}, "", err
	}
	if role == "" {
		switch strings.ToUpper(fmStage) {
		case "SKETCH", "DESIGN":
			role = vantage.StageRoleOpen
		case "DECIDED":
			role = vantage.StageRoleReady
		case "BUILT":
			role = vantage.StageRoleBuilt
		case "RETIRED", "SUPERSEDED", "ARCHIVED", "DEPRECATED":
			role = vantage.StageRoleDone
		}
	}
	if role == vantage.StageRoleBuilt || role == vantage.StageRoleDone {
		return CommentOutcome{}, "", nil
	}
	status, err := idx.Status(docPath)
	if err != nil {
		return CommentOutcome{}, "", err
	}
	if status == "" {
		status = fmStatus
	}
	normStatus := strings.ToLower(strings.TrimSpace(status))

	unanswered, err := idx.DesignUnansweredQuestions(docPath)
	if err != nil {
		return CommentOutcome{}, "", err
	}

	var needsHelp *NeedsHelpSpec
	if durableDir != "" {
		nhPath := filepath.Join(durableDir, NeedsHelpFile)
		if raw, err := os.ReadFile(nhPath); err == nil {
			var spec NeedsHelpSpec
			if jErr := json.Unmarshal(raw, &spec); jErr != nil {
				return CommentOutcome{}, fmt.Sprintf("malformed %s: %v", NeedsHelpFile, jErr), nil
			}
			needsHelp = &spec
		} else if !os.IsNotExist(err) {
			return CommentOutcome{}, "", err
		}
	}

	combined := strings.ToLower(joinReplySummaries(replies))

	if len(unanswered) >= 1 {
		if !strings.EqualFold(fmStage, "DESIGN") || normStatus != "in-review" {
			return CommentOutcome{}, fmt.Sprintf(
				"%s: Outcome 1 requires status: in-review and stage: DESIGN when %d unanswered question(s) remain (got status=%q, stage=%q)",
				docPath, len(unanswered), normStatus, fmStage,
			), nil
		}
		var missingIDs []string
		for _, q := range unanswered {
			if q.ID != "" && !strings.Contains(combined, strings.ToLower(q.ID)) {
				missingIDs = append(missingIDs, q.ID)
			}
		}
		if len(missingIDs) > 0 {
			return CommentOutcome{}, fmt.Sprintf(
				"%s: Outcome 1 reply summaries must name all open question ID(s) (missing: %s)",
				docPath, strings.Join(missingIDs, ", "),
			), nil
		}
		if !containsAny(combined, "nothing is built", "not built", "not been built", "nothing built", "unbuilt") {
			return CommentOutcome{}, fmt.Sprintf(
				"%s: Outcome 1 reply summaries must state that nothing is built",
				docPath,
			), nil
		}

		out := CommentOutcome{
			Outcome:    1,
			Unanswered: unanswered,
		}
		if needsHelp != nil {
			if detail := validateNeedsHelpSpec(needsHelp, unanswered, docContent); detail != "" {
				return CommentOutcome{}, fmt.Sprintf("%s: %s", docPath, detail), nil
			}
			out.Mover = "drain"
			out.MoverTarget = "needs_help:" + needsHelp.QuestionID
			out.NeedsHelp = needsHelp
			return out, "", nil
		}

		own, err := idx.Questions(docPath)
		if err != nil {
			return CommentOutcome{}, "", err
		}
		var ownUnanswered []vantage.Question
		ownSet := map[string]bool{}
		for _, q := range own {
			if q.State != vantage.QuestionAnswered {
				ownUnanswered = append(ownUnanswered, q)
				ownSet[strings.ToUpper(q.ID)] = true
			}
		}
		deps, err := idx.DependsOn(docPath)
		if err != nil {
			return CommentOutcome{}, "", err
		}
		var upstreamTarget string
		for _, dep := range deps {
			frag := strings.TrimSpace(dep.Fragment)
			if frag == "" || !strings.HasPrefix(strings.ToUpper(frag), "OQ-") {
				continue
			}
			for _, u := range unanswered {
				if strings.EqualFold(u.ID, frag) {
					target := filepath.ToSlash(filepath.Clean(dep.Target))
					if target == "" || target == "." {
						target = docPath
					}
					upstreamTarget = target + "#" + frag
					break
				}
			}
			if upstreamTarget != "" {
				break
			}
		}

		hasOwnerDocQuestion := false
		for _, q := range ownUnanswered {
			if questionIsOwnerChat(docContent, q.ID) || upstreamTarget == "" && !questionIsLocked(docContent, q.ID) {
				hasOwnerDocQuestion = true
				break
			}
		}
		switch {
		case hasOwnerDocQuestion:
			out.Mover = "owner"
			out.MoverTarget = docPath
		case upstreamTarget != "":
			out.Mover = "owner"
			out.MoverTarget = upstreamTarget
		default:
			return CommentOutcome{}, fmt.Sprintf(
				"%s: Outcome 1 with only 🔒 question(s) requires depends-on <dep-doc>#OQ-* or %s",
				docPath, NeedsHelpFile,
			), nil
		}
		return out, "", nil
	}

	// Outcome 2: zero unanswered questions.
	if needsHelp != nil {
		return CommentOutcome{}, fmt.Sprintf(
			"%s: %s cannot be written under Outcome 2 when zero unanswered questions remain",
			docPath, NeedsHelpFile,
		), nil
	}
	if !strings.EqualFold(fmStage, "DECIDED") || normStatus != "accepted" {
		return CommentOutcome{}, fmt.Sprintf(
			"%s: Outcome 2 requires status: accepted and stage: DECIDED when zero unanswered questions remain (got status=%q, stage=%q)",
			docPath, normStatus, fmStage,
		), nil
	}
	if !containsAny(combined, "zero open question", "no open question", "0 open question", "no unanswered question", "no remaining open question", "no questions remain") {
		return CommentOutcome{}, fmt.Sprintf(
			"%s: Outcome 2 reply summaries must state that zero open questions remain",
			docPath,
		), nil
	}
	if !containsAny(combined, "planning", "moved to plan", "to plan", "re-plan", "replan") {
		return CommentOutcome{}, fmt.Sprintf(
			"%s: Outcome 2 reply summaries must state that the design moved to planning",
			docPath,
		), nil
	}
	if !containsAny(combined, "not built", "not yet built", "nothing is built", "not been built", "unbuilt") {
		return CommentOutcome{}, fmt.Sprintf(
			"%s: Outcome 2 reply summaries must state that the code is not built yet",
			docPath,
		), nil
	}

	planPath := strings.TrimSuffix(docPath, ".md") + "-plan.md"
	planStage, planCurrent := inspectCompanionPlanState(ctx, rootDir, planPath, headSHA, docContent, git)
	return CommentOutcome{
		Outcome:     2,
		PlanStage:   planStage,
		PlanCurrent: planCurrent,
	}, "", nil
}

func validateNeedsHelpSpec(spec *NeedsHelpSpec, unanswered []vantage.Question, docContent string) string {
	kind := strings.ToLower(strings.TrimSpace(spec.Kind))
	if kind != "investigation" && kind != "defect" {
		return fmt.Sprintf("%s: invalid kind %q (want investigation or defect)", NeedsHelpFile, spec.Kind)
	}
	spec.Kind = kind
	qid := strings.TrimSpace(spec.QuestionID)
	if qid == "" {
		return fmt.Sprintf("%s: missing question_id", NeedsHelpFile)
	}
	matched := false
	for _, q := range unanswered {
		if strings.EqualFold(q.ID, qid) {
			matched = true
			break
		}
	}
	if !matched {
		return fmt.Sprintf("%s: question_id %q does not match an unanswered question on the document", NeedsHelpFile, qid)
	}
	if questionIsOwnerChat(docContent, qid) && !questionIsLocked(docContent, qid) {
		return fmt.Sprintf("%s: question_id %q is a 💬 owner question, not a 🔒 question", NeedsHelpFile, qid)
	}
	if strings.TrimSpace(spec.Title) == "" {
		return fmt.Sprintf("%s: missing title", NeedsHelpFile)
	}
	if strings.TrimSpace(spec.Prompt) == "" {
		return fmt.Sprintf("%s: missing prompt", NeedsHelpFile)
	}
	for _, p := range spec.AllowedPaths {
		clean := filepath.ToSlash(filepath.Clean(strings.TrimSpace(p)))
		if clean == "" || clean == "." || filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
			return fmt.Sprintf("%s: invalid allowed_paths entry %q", NeedsHelpFile, p)
		}
	}
	return ""
}

func questionIsOwnerChat(docContent, qid string) bool {
	return questionLineContains(docContent, qid, "💬")
}

func questionIsLocked(docContent, qid string) bool {
	return questionLineContains(docContent, qid, "🔒")
}

func questionLineContains(docContent, qid, marker string) bool {
	upper := strings.ToUpper(strings.TrimSpace(qid))
	if upper == "" {
		return false
	}
	for _, line := range strings.Split(strings.ReplaceAll(docContent, "\r\n", "\n"), "\n") {
		if strings.Contains(strings.ToUpper(line), upper) && strings.Contains(line, marker) {
			return true
		}
	}
	return false
}

func inspectCompanionPlanState(ctx context.Context, rootDir, planPath, headSHA, docContent string, git GitRunner) (string, bool) {
	var planContent string
	if raw, err := os.ReadFile(filepath.Join(rootDir, filepath.FromSlash(planPath))); err == nil {
		planContent = string(raw)
	} else if git != nil && headSHA != "" {
		var gitErr error
		planContent, gitErr = git(ctx, rootDir, "show", headSHA+":"+planPath)
		if gitErr != nil {
			return "", false
		}
	} else {
		return "", false
	}
	planStage, _, hasStage := parseFrontmatterStageAndStatus(planContent)
	if !hasStage {
		return "", false
	}
	if !strings.EqualFold(planStage, "DECIDED") {
		return planStage, false
	}
	m := planStampRe.FindStringSubmatch(planContent)
	if m == nil {
		return planStage, false
	}
	h := sha1.New() //nolint:gosec // git blob identity is SHA-1
	fmt.Fprintf(h, "blob %d\x00", len(docContent))
	h.Write([]byte(docContent))
	return planStage, m[1] == fmt.Sprintf("%x", h.Sum(nil))
}

func joinReplySummaries(replies []CommentReplySummary) string {
	var parts []string
	for _, r := range replies {
		parts = append(parts, r.Summary)
	}
	return strings.Join(parts, "\n")
}

func containsAny(haystack string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(haystack, n) {
			return true
		}
	}
	return false
}
