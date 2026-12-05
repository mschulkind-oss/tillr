package designsettle

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/docquestions"
	"github.com/mschulkind-oss/tillr/vantage"
	"github.com/pelletier/go-toml/v2"
)

// GitRunner executes a git subcommand in dir and returns stdout.
type GitRunner func(ctx context.Context, dir string, args ...string) (string, error)

type candidateDesign struct {
	path    string
	stage   string
	status  string
	content string
}

// ValidateZeroOQStage enforces design-zero-oq-stage-mismatch on design-seat and
// comment-item candidates: any created or modified non-plan design with a frontmatter
// stage: whose DesignUnansweredQuestions is empty while StageRole == "open" (SKETCH or
// DESIGN) or status is draft or in-review is refused before gate/landing.
func ValidateZeroOQStage(ctx context.Context, itemID, seat, worktree, baseSHA, headSHA string, questionsCmd []string, preloaded *vantage.VantageIndex, git GitRunner) (string, error) {
	if seat != "design" && !item.IsCommentItem(itemID) {
		return "", nil
	}
	if worktree == "" || baseSHA == "" || headSHA == "" || baseSHA == headSHA || git == nil {
		return "", nil
	}
	out, err := git(ctx, worktree, "diff", "--name-only", "--diff-filter=ACMRT", "-z", baseSHA+".."+headSHA)
	if err != nil {
		return "", err
	}
	var designs []candidateDesign
	seen := map[string]bool{}
	for _, rawPath := range strings.Split(out, "\x00") {
		p := filepath.ToSlash(strings.TrimSpace(rawPath))
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		if !strings.HasSuffix(p, ".md") || strings.HasSuffix(p, "-plan.md") || isExcludedMarkdownPath(p) {
			continue
		}
		content, err := readCandidateFile(ctx, worktree, headSHA, p, git)
		if err != nil {
			return "", err
		}
		fmStage, fmStatus, hasStage := parseFrontmatterStageAndStatus(content)
		if !hasStage {
			continue
		}
		designs = append(designs, candidateDesign{path: p, stage: fmStage, status: fmStatus, content: content})
	}
	if len(designs) == 0 {
		return "", nil
	}
	sort.Slice(designs, func(i, j int) bool { return designs[i].path < designs[j].path })

	var idx vantage.VantageIndex
	if preloaded != nil {
		idx = *preloaded
	} else {
		var err error
		idx, err = readCandidateIndex(ctx, worktree, headSHA, designs, git)
		if err != nil {
			return "", err
		}
	}

	var findings []string
	for _, d := range designs {
		unanswered, err := idx.DesignUnansweredQuestions(d.path)
		if err != nil {
			return "", err
		}
		if len(unanswered) > 0 {
			continue
		}
		role, err := idx.StageRole(d.path)
		if err != nil {
			return "", err
		}
		if role == "" {
			switch strings.ToUpper(d.stage) {
			case "SKETCH", "DESIGN":
				role = vantage.StageRoleOpen
			}
		}
		status, err := idx.Status(d.path)
		if err != nil {
			return "", err
		}
		if status == "" {
			status = d.status
		}
		normStatus := strings.ToLower(strings.TrimSpace(status))
		if role == vantage.StageRoleOpen || normStatus == "draft" || normStatus == "in-review" {
			findings = append(findings, fmt.Sprintf(
				"%s: zero unanswered questions while stage=%s (role=%q) and status=%q; add an unanswered question directive or set status: accepted and stage: DECIDED",
				d.path, d.stage, role, normStatus,
			))
		}
	}
	if len(findings) > 0 {
		return strings.Join(findings, "; "), nil
	}
	return "", nil
}

func isExcludedMarkdownPath(p string) bool {
	for _, part := range strings.Split(p, "/") {
		if part == ".forks" || part == "node_modules" || part == ".yolo" {
			return true
		}
	}
	return false
}

func readCandidateFile(ctx context.Context, worktree, headSHA, p string, git GitRunner) (string, error) {
	if headSHA != "" && git != nil {
		return git(ctx, worktree, "show", headSHA+":"+p)
	}
	raw, err := os.ReadFile(filepath.Join(worktree, filepath.FromSlash(p)))
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

type vantagePlanningConfig struct {
	Planning struct {
		Stages map[string]string `toml:"stages"`
	} `toml:"planning"`
}

func readStagesAtCommit(ctx context.Context, worktree, headSHA string, git GitRunner) (map[string]string, error) {
	listed, err := git(ctx, worktree, "ls-tree", "--name-only", headSHA, ".vantage.toml")
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(listed) == "" {
		return docquestions.DefaultStages(), nil
	}
	raw, err := git(ctx, worktree, "show", headSHA+":.vantage.toml")
	if err != nil {
		return nil, err
	}
	var cfg vantagePlanningConfig
	if err := toml.Unmarshal([]byte(raw), &cfg); err != nil {
		return nil, fmt.Errorf("parsing .vantage.toml at %s: %w", headSHA, err)
	}
	if len(cfg.Planning.Stages) == 0 {
		return docquestions.DefaultStages(), nil
	}
	return cfg.Planning.Stages, nil
}

// readCandidateIndex builds a docquestions.Index from the candidate commit headSHA
// so stage roles, status, own questions, and #OQ-* depends-on targets are all
// evaluated consistently against headSHA rather than the working tree on disk.
func readCandidateIndex(ctx context.Context, worktree, headSHA string, designs []candidateDesign, git GitRunner) (vantage.VantageIndex, error) {
	stages, err := readStagesAtCommit(ctx, worktree, headSHA, git)
	if err != nil {
		return vantage.VantageIndex{}, err
	}
	docs := make([]docquestions.DocumentInfo, 0, len(designs))
	parsed := make(map[string]bool, len(designs))
	for _, d := range designs {
		info := docquestions.ParseDocument(d.path, []byte(d.content), stages)
		docs = append(docs, info)
		parsed[info.Path] = true
	}
	for i := 0; i < len(designs); i++ {
		for _, dep := range docs[i].DependsOn {
			if strings.TrimSpace(dep.Fragment) == "" {
				continue
			}
			target := filepath.ToSlash(filepath.Clean(dep.Target))
			if target == "" || target == "." || parsed[target] {
				continue
			}
			parsed[target] = true
			listed, err := git(ctx, worktree, "ls-tree", "--name-only", headSHA, "--", target)
			if err != nil {
				return vantage.VantageIndex{}, err
			}
			if strings.TrimSpace(listed) == "" {
				continue
			}
			raw, err := git(ctx, worktree, "show", headSHA+":"+target)
			if err != nil {
				return vantage.VantageIndex{}, err
			}
			docs = append(docs, docquestions.ParseDocument(target, []byte(raw), stages))
		}
	}
	return docquestions.NewIndex(stages, docs), nil
}

func parseFrontmatterStageAndStatus(text string) (stage, status string, hasStage bool) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(text, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return "", "", false
	}
	end := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			end = i
			break
		}
	}
	if end < 0 {
		return "", "", false
	}
	for i := 1; i < end; i++ {
		trimmed := strings.TrimSpace(lines[i])
		if strings.HasPrefix(trimmed, "stage:") {
			stage = stripYAMLValue(strings.TrimPrefix(trimmed, "stage:"))
		} else if strings.HasPrefix(trimmed, "status:") {
			status = stripYAMLValue(strings.TrimPrefix(trimmed, "status:"))
		}
	}
	return stage, status, stage != ""
}

func stripYAMLValue(v string) string {
	if idx := strings.Index(v, " #"); idx >= 0 {
		v = v[:idx]
	}
	return strings.Trim(strings.TrimSpace(v), "\"'")
}
