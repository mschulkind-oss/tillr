package designsettle

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

// ValidateCompanionPlans validates any companion plan (*-plan.md) created at
// DECIDED, promoted to DECIDED, or with modified ## Tasks at DECIDED between
// baseSHA and headSHA using item.CheckCompanionPlanWithOptions. When trunkTip is
// non-empty (such as in landCandidate), path existence is checked against
// trunkTip overlaid with paths added in baseSHA..headSHA. Tasks already in a
// finished state in storePath and Design-stamped-at-only refreshes are skipped.
func ValidateCompanionPlans(ctx context.Context, worktree, baseSHA, headSHA, trunkTip, storePath string, git GitRunner) (string, error) {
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

	addedPaths, err := candidateAddedPaths(ctx, worktree, baseSHA, headSHA, git)
	if err != nil {
		return "", err
	}
	finishedIDs, err := readFinishedItemIDs(ctx, storePath)
	if err != nil {
		return "", err
	}

	var findings []string
	for _, p := range plansToCheck {
		report, err := item.CheckCompanionPlanWithOptions(worktree, p, item.CheckPlanOptions{
			TrunkRef:    trunkTip,
			AddedPaths:  addedPaths,
			FinishedIDs: finishedIDs,
		})
		if err != nil {
			return "", err
		}
		for _, f := range report.Findings {
			if f.Heading != "" {
				findings = append(findings, fmt.Sprintf("%s: %s:%d (%s): %s", f.Rule, f.File, f.Line, f.Heading, f.Message))
			} else {
				findings = append(findings, fmt.Sprintf("%s: %s:%d: %s", f.Rule, f.File, f.Line, f.Message))
			}
		}
	}
	return strings.Join(findings, "; "), nil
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

func candidateAddedPaths(ctx context.Context, worktree, baseSHA, headSHA string, git GitRunner) ([]string, error) {
	out, err := git(ctx, worktree, "diff", "--name-only", "--diff-filter=ACR", "-z", baseSHA+".."+headSHA)
	if err != nil {
		return nil, err
	}
	var added []string
	seen := map[string]bool{}
	for _, raw := range strings.Split(out, "\x00") {
		p := filepath.ToSlash(strings.TrimSpace(raw))
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		added = append(added, p)
	}
	return added, nil
}

func readFinishedItemIDs(ctx context.Context, storePath string) (map[string]bool, error) {
	if storePath == "" {
		return nil, nil
	}
	if _, err := os.Stat(storePath); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return nil, err
	}
	defer s.Close()

	finished := map[string]bool{}
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		rec, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		rows, err := r.Query(`SELECT item_id, state FROM items`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, state string
			if err := rows.Scan(&id, &state); err != nil {
				return err
			}
			if slices.Contains(rec.Parsed.Finished, state) {
				finished[id] = true
			}
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return finished, nil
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
