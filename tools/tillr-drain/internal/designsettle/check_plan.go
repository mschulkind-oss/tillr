package designsettle

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-item/docshare"
	"github.com/mschulkind-oss/tillr-item/item"
)

// ValidateCompanionPlans validates any companion plan (*-plan.md) under the configured
// [sync] design_dirs (default docs/design/) created at DECIDED, promoted to DECIDED, or with
// modified ## Tasks at DECIDED between baseSHA and headSHA using item.CheckCompanionPlan.
// Plans outside design_dirs (for example docs/research/*-plan.md) are never checked.
// Design-stamped-at-only refreshes are skipped.
func ValidateCompanionPlans(ctx context.Context, worktree, baseSHA, headSHA string, git GitRunner) (string, error) {
	if worktree == "" || baseSHA == "" || headSHA == "" || baseSHA == headSHA || git == nil {
		return "", nil
	}
	out, err := git(ctx, worktree, "diff", "--name-only", "--diff-filter=ACMRT", "-z", baseSHA+".."+headSHA)
	if err != nil {
		return "", err
	}
	var candidatePlans []string
	seen := map[string]bool{}
	for _, rawPath := range strings.Split(out, "\x00") {
		p := filepath.ToSlash(strings.TrimSpace(rawPath))
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		if !strings.HasSuffix(p, "-plan.md") || isExcludedMarkdownPath(p) {
			continue
		}
		candidatePlans = append(candidatePlans, p)
	}
	if len(candidatePlans) == 0 {
		return "", nil
	}
	syncCfg, err := item.ReadSyncSettings(worktree)
	if err != nil {
		return "", err
	}
	designDirs := syncCfg.EffectiveDesignDirs()
	var designPlans []string
	for _, p := range candidatePlans {
		if docshare.InDesignDir(p, designDirs) {
			designPlans = append(designPlans, p)
		}
	}
	candidatePlans = designPlans
	sort.Strings(candidatePlans)

	var plansToCheck []string
	for _, p := range candidatePlans {
		check, err := shouldValidateCompanionPlan(ctx, worktree, baseSHA, headSHA, p, git)
		if err != nil {
			return "", err
		}
		if check {
			plansToCheck = append(plansToCheck, p)
		}
	}
	if len(plansToCheck) == 0 {
		return "", nil
	}

	var findings []string
	loadHead := headDocumentLoader(ctx, worktree, headSHA, git)
	loadBase := headDocumentLoader(ctx, worktree, baseSHA, git)
	for _, p := range plansToCheck {
		planContent, err := readCandidateFile(ctx, worktree, headSHA, p, git)
		if err != nil {
			return "", err
		}
		report, err := item.CheckCompanionPlanContent(worktree, p, []byte(planContent), item.CheckPlanOptions{LoadDocument: loadHead})
		if err != nil {
			return "", err
		}
		headFindings := report.Findings
		baseContent, existedInBase, err := readBaseCompanionPlan(ctx, worktree, baseSHA, p, git)
		if err != nil {
			return "", err
		}
		if existedInBase {
			baseReport, err := item.CheckCompanionPlanContent(worktree, p, []byte(baseContent), item.CheckPlanOptions{LoadDocument: loadBase})
			if err != nil {
				return "", err
			}
			headFindings = newTaskInvalidFindings(headFindings, baseReport.Findings)
		}
		for _, f := range headFindings {
			if f.Heading != "" {
				findings = append(findings, fmt.Sprintf("%s: %s:%d (%s): %s", f.Rule, f.File, f.Line, f.Heading, f.Message))
			} else {
				findings = append(findings, fmt.Sprintf("%s: %s:%d: %s", f.Rule, f.File, f.Line, f.Message))
			}
		}
	}
	return strings.Join(findings, "; "), nil
}

// readBaseCompanionPlan reads a plan's bytes at baseSHA; existed is false when the path is absent there.
func readBaseCompanionPlan(ctx context.Context, worktree, baseSHA, p string, git GitRunner) (content string, existed bool, err error) {
	if _, err := git(ctx, worktree, "cat-file", "-e", baseSHA+":"+p); err != nil {
		return "", false, nil
	}
	content, err = git(ctx, worktree, "show", baseSHA+":"+p)
	if err != nil {
		return "", false, err
	}
	return content, true, nil
}

// newTaskInvalidFindings keeps every head finding except a plan-task-invalid finding that the
// same plan already carried at base_sha. Matching ignores line numbers, so an edit that shifts
// a pre-existing defect does not count as new; each base finding absorbs at most one head finding.
func newTaskInvalidFindings(head, base []item.SyncNote) []item.SyncNote {
	preexisting := map[string]int{}
	for _, f := range base {
		if f.Rule == ruleTaskInvalidName {
			preexisting[taskInvalidKey(f)]++
		}
	}
	var kept []item.SyncNote
	for _, f := range head {
		if f.Rule == ruleTaskInvalidName && preexisting[taskInvalidKey(f)] > 0 {
			preexisting[taskInvalidKey(f)]--
			continue
		}
		kept = append(kept, f)
	}
	return kept
}

const ruleTaskInvalidName = "plan-task-invalid"

func taskInvalidKey(f item.SyncNote) string {
	return f.ItemID + "\x00" + f.Heading + "\x00" + f.Message
}

// headDocumentLoader reads documents from headSHA only. A path absent at headSHA is reported as
// not found, never read from the checkout, so a deleted or stale working-tree copy cannot stand in.
func headDocumentLoader(ctx context.Context, worktree, headSHA string, git GitRunner) func(string) (string, bool, error) {
	return func(relPath string) (string, bool, error) {
		if _, err := git(ctx, worktree, "cat-file", "-e", headSHA+":"+relPath); err != nil {
			return "", false, nil
		}
		content, err := git(ctx, worktree, "show", headSHA+":"+relPath)
		if err != nil {
			return "", false, err
		}
		return content, true, nil
	}
}

func shouldValidateCompanionPlan(ctx context.Context, worktree, baseSHA, headSHA, p string, git GitRunner) (bool, error) {
	headContent, err := readCandidateFile(ctx, worktree, headSHA, p, git)
	if err != nil {
		return false, err
	}
	headStage, _, _ := parseFrontmatterStageAndStatus(headContent)
	headStage = strings.ToUpper(strings.TrimSpace(headStage))

	_, err = git(ctx, worktree, "cat-file", "-e", baseSHA+":"+p)
	existedInBase := err == nil
	if !existedInBase {
		return true, nil
	}
	baseContent, err := git(ctx, worktree, "show", baseSHA+":"+p)
	if err != nil {
		return false, err
	}
	if isDesignStampOnlyRefresh(baseContent, headContent) {
		return false, nil
	}
	if headStage != "DECIDED" {
		return true, nil
	}
	baseStage, _, _ := parseFrontmatterStageAndStatus(baseContent)
	baseStage = strings.ToUpper(strings.TrimSpace(baseStage))
	if baseStage != "DECIDED" {
		return true, nil
	}
	return extractTasksSection(baseContent) != extractTasksSection(headContent), nil
}

func isDesignStampOnlyRefresh(baseContent, headContent string) bool {
	return stripDesignStampLines(baseContent) == stripDesignStampLines(headContent)
}

func stripDesignStampLines(content string) string {
	norm := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "**Design stamped at:**") {
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

func extractTasksSection(content string) string {
	norm := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	inFence := false
	fenceChar := byte(0)
	fenceLen := 0
	start := -1
	end := len(lines)
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if len(trimmed) >= 3 && (trimmed[0] == '`' || trimmed[0] == '~') {
			ch := trimmed[0]
			n := 0
			for n < len(trimmed) && trimmed[n] == ch {
				n++
			}
			if n >= 3 {
				if !inFence {
					inFence = true
					fenceChar = ch
					fenceLen = n
					continue
				}
				if ch == fenceChar && n >= fenceLen && strings.TrimSpace(trimmed[n:]) == "" {
					inFence = false
					continue
				}
			}
		}
		if inFence {
			continue
		}
		if strings.HasPrefix(trimmed, "#") {
			level := 0
			for level < len(trimmed) && trimmed[level] == '#' {
				level++
			}
			if level > 0 && (level == len(trimmed) || trimmed[level] == ' ' || trimmed[level] == '\t') {
				title := strings.TrimSpace(trimmed[level:])
				if start < 0 && level == 2 && title == "Tasks" {
					start = i
					continue
				}
				if start >= 0 && level <= 2 {
					end = i
					break
				}
			}
		}
	}
	if start < 0 {
		return ""
	}
	return strings.Join(lines[start:end], "\n")
}
