package designsettle

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/docquestions"
	"github.com/mschulkind-oss/tillr/vantage"
)

// DesignAuditCandidateInput configures pre-gate mechanical design-audit stamping
// or clearing on a candidate commit.
type DesignAuditCandidateInput struct {
	ItemID             string
	Seat               string
	Worktree           string
	BaseSHA            string
	HeadSHA            string
	PlanReadyRequested bool
	Preloaded          *vantage.VantageIndex
	Git                GitRunner
}

// SettleDesignAuditCandidate mechanically clears or stamps `design-audit:` on
// frontmatter-bearing non-plan Markdown documents touched by a design-seat or
// item-comment-* candidate, amending the lane's single commit before gate.
func SettleDesignAuditCandidate(ctx context.Context, in DesignAuditCandidateInput) (string, bool, error) {
	if in.Seat != "design" && !item.IsCommentItem(in.ItemID) {
		return in.HeadSHA, false, nil
	}
	if in.Worktree == "" || in.BaseSHA == "" || in.HeadSHA == "" || in.BaseSHA == in.HeadSHA || in.Git == nil {
		return in.HeadSHA, false, nil
	}
	curHead, err := in.Git(ctx, in.Worktree, "rev-parse", "HEAD")
	if err != nil || strings.TrimSpace(curHead) != in.HeadSHA {
		return in.HeadSHA, false, nil
	}
	out, err := in.Git(ctx, in.Worktree, "diff", "--name-only", "--diff-filter=ACMRT", "-z", in.BaseSHA+".."+in.HeadSHA)
	if err != nil {
		return in.HeadSHA, false, err
	}
	var designs []candidateDesign
	touchedPlans := map[string]bool{}
	seen := map[string]bool{}
	for _, rawPath := range strings.Split(out, "\x00") {
		p := filepath.ToSlash(strings.TrimSpace(rawPath))
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		if !strings.HasSuffix(p, ".md") || isExcludedMarkdownPath(p) {
			continue
		}
		if strings.HasSuffix(p, "-plan.md") {
			touchedPlans[p] = true
			continue
		}
		content, err := readCandidateFile(ctx, in.Worktree, in.HeadSHA, p, in.Git)
		if err != nil {
			return in.HeadSHA, false, err
		}
		if !hasYAMLFrontmatter(content) {
			continue
		}
		fmStage, fmStatus, _ := parseFrontmatterStageAndStatus(content)
		designs = append(designs, candidateDesign{path: p, stage: fmStage, status: fmStatus, content: content})
	}
	if len(designs) == 0 {
		return in.HeadSHA, false, nil
	}
	sort.Slice(designs, func(i, j int) bool { return designs[i].path < designs[j].path })

	var idx vantage.VantageIndex
	if in.Preloaded != nil {
		idx = *in.Preloaded
	} else {
		idx, err = readCandidateIndex(ctx, in.Worktree, in.HeadSHA, designs, in.Git)
		if err != nil {
			return in.HeadSHA, false, err
		}
	}

	decidedPlans := map[string]bool{}
	for planPath := range touchedPlans {
		planContent, err := readCandidateFile(ctx, in.Worktree, in.HeadSHA, planPath, in.Git)
		if err != nil {
			return in.HeadSHA, false, err
		}
		planStage, _, _ := parseFrontmatterStageAndStatus(planContent)
		if strings.EqualFold(strings.TrimSpace(planStage), "DECIDED") {
			decidedPlans[planPath] = true
		}
	}

	modified := false
	for _, d := range designs {
		unanswered, err := idx.DesignUnansweredQuestions(d.path)
		if err != nil {
			return in.HeadSHA, false, err
		}
		raw := []byte(d.content)
		if len(unanswered) == 0 {
			cleared, err := vantage.ClearDesignAudit(raw)
			if err != nil || bytes.Equal(cleared, raw) {
				continue
			}
			if err := writeWorktreeFileAndStage(ctx, in.Worktree, d.path, cleared, in.Git); err != nil {
				return in.HeadSHA, false, err
			}
			modified = true
			continue
		}
		role, err := idx.StageRole(d.path)
		if err != nil {
			return in.HeadSHA, false, err
		}
		if role == "" {
			switch strings.ToUpper(strings.TrimSpace(d.stage)) {
			case "SKETCH", "DESIGN", "PROVISIONAL":
				role = vantage.StageRoleOpen
			}
		}
		if role != vantage.StageRoleOpen {
			continue
		}
		status := ""
		planPath := strings.TrimSuffix(d.path, ".md") + "-plan.md"
		if in.PlanReadyRequested && !strings.EqualFold(strings.TrimSpace(d.stage), "PROVISIONAL") && !decidedPlans[planPath] {
			status = vantage.DesignAuditStatusPlanReady
		}
		stamped, err := vantage.StampDesignAudit(d.path, raw, unanswered, status)
		if err != nil || bytes.Equal(stamped, raw) {
			continue
		}
		if err := writeWorktreeFileAndStage(ctx, in.Worktree, d.path, stamped, in.Git); err != nil {
			return in.HeadSHA, false, err
		}
		modified = true
	}
	if !modified {
		return in.HeadSHA, false, nil
	}
	if _, err := in.Git(ctx, in.Worktree, "-c", "core.hooksPath=/dev/null", "commit", "--amend", "--no-edit"); err != nil {
		return in.HeadSHA, false, err
	}
	newHead, err := in.Git(ctx, in.Worktree, "rev-parse", "HEAD")
	if err != nil {
		return in.HeadSHA, false, err
	}
	return strings.TrimSpace(newHead), true, nil
}

// CandidateDesignUnanswered evaluates live unanswered questions for docPath in worktree
// (using headSHA when non-empty, or the worktree file on disk).
func CandidateDesignUnanswered(ctx context.Context, worktree, headSHA, docPath string, preloaded *vantage.VantageIndex, git GitRunner) ([]vantage.Question, error) {
	if preloaded != nil {
		return preloaded.DesignUnansweredQuestions(docPath)
	}
	if worktree == "" || docPath == "" {
		return nil, nil
	}
	cleanPath := filepath.ToSlash(filepath.Clean(docPath))
	var raw []byte
	var err error
	if headSHA != "" && git != nil {
		var listed string
		listed, err = git(ctx, worktree, "ls-tree", "--name-only", headSHA, "--", cleanPath)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(listed) == "" {
			return nil, nil
		}
		var content string
		content, err = readCandidateFile(ctx, worktree, headSHA, cleanPath, git)
		if err != nil {
			return nil, err
		}
		raw = []byte(content)
	} else {
		raw, err = os.ReadFile(filepath.Join(worktree, filepath.FromSlash(cleanPath)))
		if err != nil {
			if os.IsNotExist(err) {
				return nil, nil
			}
			return nil, err
		}
	}
	fmStage, fmStatus, _ := parseFrontmatterStageAndStatus(string(raw))
	designs := []candidateDesign{{path: cleanPath, stage: fmStage, status: fmStatus, content: string(raw)}}
	var idx vantage.VantageIndex
	if headSHA != "" && git != nil {
		idx, err = readCandidateIndex(ctx, worktree, headSHA, designs, git)
		if err != nil {
			return nil, err
		}
	} else {
		stages := docquestions.DefaultStages()
		info := docquestions.ParseDocument(cleanPath, raw, stages)
		docs := []docquestions.DocumentInfo{info}
		seen := map[string]bool{info.Path: true}
		for _, dep := range info.DependsOn {
			if strings.TrimSpace(dep.Fragment) == "" {
				continue
			}
			target := filepath.ToSlash(filepath.Clean(dep.Target))
			if target == "" || target == "." || seen[target] {
				continue
			}
			seen[target] = true
			depRaw, depErr := os.ReadFile(filepath.Join(worktree, filepath.FromSlash(target)))
			if depErr != nil {
				continue
			}
			docs = append(docs, docquestions.ParseDocument(target, depRaw, stages))
		}
		idx = docquestions.NewIndex(stages, docs)
	}
	return idx.DesignUnansweredQuestions(cleanPath)
}

// StampDesignAuditFile stamps design-audit: onto raw for docPath and writes the updated
// bytes to worktree when changed.
func StampDesignAuditFile(worktree, docPath string, raw []byte, unanswered []vantage.Question) (bool, error) {
	if !hasYAMLFrontmatter(string(raw)) || len(unanswered) == 0 {
		return false, nil
	}
	stamped, err := vantage.StampDesignAudit(docPath, raw, unanswered, "")
	if err != nil {
		return false, err
	}
	if bytes.Equal(stamped, raw) {
		return false, nil
	}
	fullPath := filepath.Join(worktree, filepath.FromSlash(docPath))
	if err := os.WriteFile(fullPath, stamped, 0o644); err != nil {
		return false, err
	}
	return true, nil
}

// ObstacleCitesOpenOQ reports whether an OBSTACLE: owner QUESTION field cites any open
// question in unanswered for docPath (either as `<doc>#<OQ-ID>` or by `<OQ-ID>` token).
func ObstacleCitesOpenOQ(docPath, questionText string, unanswered []vantage.Question) bool {
	text := strings.TrimSpace(questionText)
	if text == "" || len(unanswered) == 0 {
		return false
	}
	cleanDoc := filepath.ToSlash(filepath.Clean(docPath))
	for _, q := range unanswered {
		id := strings.TrimSpace(q.ID)
		if id == "" {
			continue
		}
		src := cleanDoc
		if strings.TrimSpace(q.SourceDoc) != "" {
			src = filepath.ToSlash(filepath.Clean(q.SourceDoc))
		}
		if strings.Contains(text, src+"#"+id) || strings.Contains(text, cleanDoc+"#"+id) || containsQuestionToken(text, id) {
			return true
		}
	}
	return false
}

func containsQuestionToken(text, id string) bool {
	start := 0
	for {
		idx := strings.Index(text[start:], id)
		if idx < 0 {
			return false
		}
		pos := start + idx
		beforeOK := pos == 0 || !isQuestionIDChar(rune(text[pos-1]))
		afterPos := pos + len(id)
		afterOK := afterPos == len(text) || !isQuestionIDChar(rune(text[afterPos]))
		if beforeOK && afterOK {
			return true
		}
		start = pos + len(id)
	}
}

func isQuestionIDChar(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_'
}

func writeWorktreeFileAndStage(ctx context.Context, worktree, relPath string, data []byte, git GitRunner) error {
	fullPath := filepath.Join(worktree, filepath.FromSlash(relPath))
	if err := os.WriteFile(fullPath, data, 0o644); err != nil {
		return err
	}
	_, err := git(ctx, worktree, "add", "--", relPath)
	return err
}

func hasYAMLFrontmatter(text string) bool {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(text, "\n")
	if len(lines) < 3 || strings.TrimSpace(lines[0]) != "---" {
		return false
	}
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			return true
		}
	}
	return false
}
