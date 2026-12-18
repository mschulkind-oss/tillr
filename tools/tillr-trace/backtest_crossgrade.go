package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"
)

const (
	tierStrictE2E     = "strict_e2e"
	tierAdaptableUnit = "adaptable_unit"

	nullReasonEmptyPassingTestPool    = "empty_passing_test_pool"
	nullReasonNoCandidateTestsMatched = "no_candidate_tests_matched"

	pairOutcomeStrictPass = "strict_pass"
	pairOutcomeStrictFail = "strict_fail"
	pairOutcomeUnitPass   = "unit_pass"
	pairOutcomeUnitFail   = "unit_fail"
	pairOutcomeUnadapted  = "unadapted"
)

var (
	defaultTestGlobs = []string{
		"**/*_test.go",
		"**/test_*.py",
		"**/*_test.py",
		"**/tests/**",
		"**/test/**",
		"**/__tests__/**",
		"**/*.test.{ts,tsx,js,jsx}",
		"**/*.spec.{ts,tsx,js,jsx}",
		"**/*_test.rs",
	}
	defaultE2EGlobs = []string{
		"**/e2e/**",
		"**/integration/**",
		"**/*_e2e*",
		"**/*_integration*",
		"**/*.e2e.*",
		"**/cmd/**/*_test.go",
	}
)

// matchGlob reports whether relPath matches pattern, supporting `**` and `{a,b,c}`.
func matchGlob(pattern, relPath string) bool {
	normPath := normalizeSlashPath(relPath)
	if normPath == "" {
		return false
	}
	pathSegs := strings.Split(normPath, "/")
	for _, expanded := range expandGlobBraces(pattern) {
		normPat := normalizeSlashPath(expanded)
		if normPat == "" {
			continue
		}
		if matchGlobSegments(strings.Split(normPat, "/"), pathSegs) {
			return true
		}
	}
	return false
}

func matchAnyGlob(patterns []string, relPath string) bool {
	for _, pat := range patterns {
		if matchGlob(pat, relPath) {
			return true
		}
	}
	return false
}

func normalizeSlashPath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	p = strings.TrimPrefix(p, "./")
	p = strings.TrimPrefix(p, "/")
	p = strings.TrimSuffix(p, "/")
	return p
}

func expandGlobBraces(pattern string) []string {
	open := strings.IndexByte(pattern, '{')
	if open < 0 {
		return []string{pattern}
	}
	closeRel := strings.IndexByte(pattern[open:], '}')
	if closeRel < 0 {
		return []string{pattern}
	}
	closeIdx := open + closeRel
	prefix := pattern[:open]
	suffix := pattern[closeIdx+1:]
	var out []string
	for _, alt := range strings.Split(pattern[open+1:closeIdx], ",") {
		out = append(out, expandGlobBraces(prefix+alt+suffix)...)
	}
	return out
}

func matchGlobSegments(patSegs, pathSegs []string) bool {
	for len(patSegs) > 0 {
		seg := patSegs[0]
		if seg == "**" {
			for len(patSegs) > 1 && patSegs[1] == "**" {
				patSegs = patSegs[1:]
			}
			if len(patSegs) == 1 {
				return true
			}
			for i := 0; i <= len(pathSegs); i++ {
				if matchGlobSegments(patSegs[1:], pathSegs[i:]) {
					return true
				}
			}
			return false
		}
		if len(pathSegs) == 0 {
			return false
		}
		ok, err := path.Match(seg, pathSegs[0])
		if err != nil || !ok {
			return false
		}
		patSegs = patSegs[1:]
		pathSegs = pathSegs[1:]
	}
	return len(pathSegs) == 0
}

// CrossGradeTestSpec configures test partitioning globs and compile check command.
type CrossGradeTestSpec struct {
	TestGlobs           []string
	E2EGlobs            []string
	UnitGlobs           []string
	CompileCheckCommand string
}

// CandidateDiffInput supplies a candidate's primary gate result and unified diff.
type CandidateDiffInput struct {
	CandidateID string `json:"candidate_id"`
	GatePassed  bool   `json:"gate_passed"`
	DiffText    string `json:"diff_text"`
}

// DiffPartition splits a candidate's unified diff into production, strict E2E,
// and adaptable unit patches.
type DiffPartition struct {
	CandidateID        string   `json:"candidate_id,omitempty"`
	ProductionFiles    []string `json:"production_files,omitempty"`
	StrictE2EFiles     []string `json:"strict_e2e_files,omitempty"`
	AdaptableUnitFiles []string `json:"adaptable_unit_files,omitempty"`
	ProductionPatch    string   `json:"production_patch,omitempty"`
	StrictE2EPatch     string   `json:"strict_e2e_patch,omitempty"`
	AdaptableUnitPatch string   `json:"adaptable_unit_patch,omitempty"`
}

// CrossGradePair represents one (target, source, tier) cross-grade evaluation.
type CrossGradePair struct {
	TargetCandidateID string `json:"target_candidate_id"`
	SourceCandidateID string `json:"source_candidate_id"`
	Tier              string `json:"tier"`
}

// CrossGradePlan is the pure output of planCrossGrade.
type CrossGradePlan struct {
	TaskID     string           `json:"task_id"`
	Candidates []DiffPartition  `json:"candidates"`
	Pairs      []CrossGradePair `json:"pairs"`
	UnionScore *float64         `json:"union_score"`
	NullReason string           `json:"null_reason,omitempty"`
}

// partitionDiff splits diffText into production, strict_e2e, and adaptable_unit patches.
func partitionDiff(spec CrossGradeTestSpec, diffText string) DiffPartition {
	testGlobs := spec.TestGlobs
	if len(testGlobs) == 0 {
		testGlobs = defaultTestGlobs
	}
	e2eGlobs := spec.E2EGlobs
	if len(e2eGlobs) == 0 {
		e2eGlobs = defaultE2EGlobs
	}
	var part DiffPartition
	var prodBuf, e2eBuf, unitBuf strings.Builder
	for _, sec := range splitDiffSections(diffText) {
		switch classifyDiffFile(sec.path, sec.chunk, testGlobs, e2eGlobs, spec.UnitGlobs) {
		case tierStrictE2E:
			part.StrictE2EFiles = append(part.StrictE2EFiles, sec.path)
			e2eBuf.WriteString(sec.chunk)
		case tierAdaptableUnit:
			part.AdaptableUnitFiles = append(part.AdaptableUnitFiles, sec.path)
			unitBuf.WriteString(sec.chunk)
		default:
			part.ProductionFiles = append(part.ProductionFiles, sec.path)
			prodBuf.WriteString(sec.chunk)
		}
	}
	part.ProductionPatch = prodBuf.String()
	part.StrictE2EPatch = e2eBuf.String()
	part.AdaptableUnitPatch = unitBuf.String()
	return part
}

// planCrossGrade partitions each candidate diff and enumerates (target, source) pairs
// from gate-passing sources with non-empty test patches.
func planCrossGrade(taskID string, spec CrossGradeTestSpec, candidates []CandidateDiffInput) CrossGradePlan {
	p := CrossGradePlan{
		TaskID:     taskID,
		Candidates: make([]DiffPartition, 0, len(candidates)),
	}
	passingCount := 0
	anySourceTests := false
	type candEntry struct {
		input CandidateDiffInput
		part  DiffPartition
	}
	entries := make([]candEntry, 0, len(candidates))
	for _, c := range candidates {
		part := partitionDiff(spec, c.DiffText)
		part.CandidateID = c.CandidateID
		p.Candidates = append(p.Candidates, part)
		entries = append(entries, candEntry{input: c, part: part})
		if c.GatePassed {
			passingCount++
			if part.StrictE2EPatch != "" || part.AdaptableUnitPatch != "" {
				anySourceTests = true
			}
		}
	}
	if passingCount == 0 {
		p.NullReason = nullReasonEmptyPassingTestPool
		return p
	}
	if !anySourceTests {
		p.NullReason = nullReasonNoCandidateTestsMatched
		return p
	}
	for _, target := range entries {
		for _, source := range entries {
			if source.input.CandidateID == target.input.CandidateID || !source.input.GatePassed {
				continue
			}
			if source.part.StrictE2EPatch != "" {
				p.Pairs = append(p.Pairs, CrossGradePair{
					TargetCandidateID: target.input.CandidateID,
					SourceCandidateID: source.input.CandidateID,
					Tier:              tierStrictE2E,
				})
			}
			if source.part.AdaptableUnitPatch != "" {
				p.Pairs = append(p.Pairs, CrossGradePair{
					TargetCandidateID: target.input.CandidateID,
					SourceCandidateID: source.input.CandidateID,
					Tier:              tierAdaptableUnit,
				})
			}
		}
	}
	if len(p.Pairs) == 0 {
		p.NullReason = nullReasonNoCandidateTestsMatched
	}
	return p
}

type diffSection struct {
	path  string
	chunk string
}

func splitDiffSections(diffText string) []diffSection {
	if strings.TrimSpace(diffText) == "" {
		return nil
	}
	lines := strings.SplitAfter(diffText, "\n")
	var sections []diffSection
	var cur strings.Builder
	inSection := false
	flush := func() {
		if !inSection {
			return
		}
		chunk := cur.String()
		sections = append(sections, diffSection{path: extractDiffPath(chunk), chunk: chunk})
		cur.Reset()
	}
	for _, line := range lines {
		if strings.HasPrefix(line, "diff --git ") {
			flush()
			inSection = true
		}
		if inSection {
			cur.WriteString(line)
		}
	}
	flush()
	return sections
}

func extractDiffPath(chunk string) string {
	var oldPath, newPath, headerPath string
	for _, line := range strings.Split(chunk, "\n") {
		if strings.HasPrefix(line, "diff --git ") {
			if idx := strings.Index(line, " b/"); idx >= 0 {
				headerPath = strings.TrimSpace(line[idx+3:])
			}
		} else if strings.HasPrefix(line, "--- a/") {
			oldPath = strings.TrimSpace(line[len("--- a/"):])
		} else if strings.HasPrefix(line, "+++ b/") {
			newPath = strings.TrimSpace(line[len("+++ b/"):])
			break
		} else if strings.HasPrefix(line, "+++ /dev/null") {
			break
		}
	}
	if newPath != "" {
		return newPath
	}
	if oldPath != "" {
		return oldPath
	}
	return headerPath
}

func classifyDiffFile(filePath, chunk string, testGlobs, e2eGlobs, unitGlobs []string) string {
	if filePath == "" {
		return "production"
	}
	isTest := matchAnyGlob(testGlobs, filePath) || (len(unitGlobs) > 0 && matchAnyGlob(unitGlobs, filePath))
	if !isTest {
		return "production"
	}
	if matchAnyGlob(e2eGlobs, filePath) || hasGoExternalTestPackage(filePath, chunk) {
		return tierStrictE2E
	}
	if len(unitGlobs) > 0 && !matchAnyGlob(unitGlobs, filePath) && !matchAnyGlob(testGlobs, filePath) {
		return "production"
	}
	return tierAdaptableUnit
}

func hasGoExternalTestPackage(filePath, chunk string) bool {
	if !strings.HasSuffix(normalizeSlashPath(filePath), "_test.go") {
		return false
	}
	for _, line := range strings.Split(chunk, "\n") {
		if strings.HasPrefix(line, "+++") || strings.HasPrefix(line, "---") {
			continue
		}
		if !strings.HasPrefix(line, "+") && !strings.HasPrefix(line, " ") {
			continue
		}
		trimmed := strings.TrimSpace(line[1:])
		if !strings.HasPrefix(trimmed, "package ") {
			continue
		}
		rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "package "))
		if idx := strings.IndexAny(rest, " \t/;"); idx >= 0 {
			rest = rest[:idx]
		}
		if strings.HasSuffix(rest, "_test") {
			return true
		}
	}
	return false
}

// CrossGradePairResult records the outcome of one (target, source, tier) pair.
type CrossGradePairResult struct {
	TargetCandidateID string `json:"target_candidate_id"`
	SourceCandidateID string `json:"source_candidate_id"`
	Tier              string `json:"tier"`
	Outcome           string `json:"outcome"`
	Adapted           bool   `json:"adapted,omitempty"`
	AdaptationPatch   string `json:"adaptation_patch,omitempty"`
	Reason            string `json:"reason,omitempty"`
}

// CrossGradeCandidateScore summarizes Union-of-Tests cross-grading for one candidate.
type CrossGradeCandidateScore struct {
	CandidateID            string            `json:"candidate_id"`
	StrictE2EPassed        int               `json:"strict_e2e_passed"`
	StrictE2ETotal         int               `json:"strict_e2e_total"`
	AdaptableUnitPassed    int               `json:"adaptable_unit_passed"`
	AdaptableUnitTotal     int               `json:"adaptable_unit_total"`
	AdaptableUnitAdapted   int               `json:"adaptable_unit_adapted"`
	AdaptableUnitUnadapted int               `json:"adaptable_unit_unadapted"`
	UnionTestsPassed       int               `json:"union_tests_passed"`
	UnionTestsTotal        int               `json:"union_tests_total"`
	UnionScore             *float64          `json:"union_score"`
	NullReasons            map[string]string `json:"null_reasons,omitempty"`
}

// CrossGradeResult aggregates per-pair outcomes and per-target Union scores.
type CrossGradeResult struct {
	TaskID     string                              `json:"task_id"`
	Records    map[string]CrossGradeCandidateScore `json:"records"`
	Pairs      []CrossGradePairResult              `json:"pairs,omitempty"`
	NullReason string                              `json:"null_reason,omitempty"`
}

// CrossGradeConfig configures runCrossGrade.
type CrossGradeConfig struct {
	Repo        string
	BaseSHA     string
	TestCommand string
	Tests       CrossGradeTestSpec
	WorkDir     string
	Timeout     time.Duration
}

// UnitAdapterFunc performs a single bounded test adaptation inside worktreeDir.
// It may only edit test files matching testGlobs.
type UnitAdapterFunc func(ctx context.Context, worktreeDir, prompt string) error

// runCrossGrade executes 2-layer Union-of-Tests cross-grading in isolated worktrees:
// verbatim strict_e2e tests and guarded 1-shot adaptable_unit tests.
func runCrossGrade(
	ctx context.Context,
	cfg CrossGradeConfig,
	p CrossGradePlan,
	adapter UnitAdapterFunc,
) (CrossGradeResult, error) {
	if cfg.Timeout <= 0 {
		cfg.Timeout = 5 * time.Minute
	}
	res := CrossGradeResult{
		TaskID:     p.TaskID,
		Records:    make(map[string]CrossGradeCandidateScore, len(p.Candidates)),
		NullReason: p.NullReason,
	}
	partByCand := make(map[string]DiffPartition, len(p.Candidates))
	for _, c := range p.Candidates {
		partByCand[c.CandidateID] = c
		res.Records[c.CandidateID] = CrossGradeCandidateScore{CandidateID: c.CandidateID}
	}
	if len(p.Pairs) == 0 {
		reason := p.NullReason
		if reason == "" {
			reason = nullReasonNoCandidateTestsMatched
		}
		res.NullReason = reason
		for cid, rec := range res.Records {
			rec.UnionScore = nil
			rec.NullReasons = map[string]string{"union_score": reason}
			res.Records[cid] = rec
		}
		return res, nil
	}
	if strings.TrimSpace(cfg.Repo) == "" || strings.TrimSpace(cfg.BaseSHA) == "" {
		return res, fmt.Errorf("cross-grade requires repo and base_sha")
	}
	if strings.TrimSpace(cfg.TestCommand) == "" {
		return res, fmt.Errorf("cross-grade requires test command")
	}

	workRoot := cfg.WorkDir
	var cleanupRoot bool
	if workRoot == "" {
		var err error
		workRoot, err = os.MkdirTemp("", "tillr-crossgrade-*")
		if err != nil {
			return res, fmt.Errorf("create crossgrade temp dir: %w", err)
		}
		cleanupRoot = true
	}
	if cleanupRoot {
		defer os.RemoveAll(workRoot)
	}

	failedUnitCounts := make(map[string]int)
	for idx, pair := range p.Pairs {
		pr, err := evaluateCrossGradePair(ctx, cfg, workRoot, idx, pair, partByCand[pair.TargetCandidateID], partByCand[pair.SourceCandidateID], adapter)
		if err != nil {
			return res, err
		}
		res.Pairs = append(res.Pairs, pr)

		rec := res.Records[pair.TargetCandidateID]
		switch pr.Outcome {
		case pairOutcomeStrictPass:
			rec.StrictE2EPassed++
			rec.StrictE2ETotal++
		case pairOutcomeStrictFail:
			rec.StrictE2ETotal++
		case pairOutcomeUnitPass:
			rec.AdaptableUnitPassed++
			rec.AdaptableUnitTotal++
			if pr.Adapted {
				rec.AdaptableUnitAdapted++
			}
		case pairOutcomeUnitFail:
			rec.AdaptableUnitTotal++
			failedUnitCounts[pair.TargetCandidateID]++
			if pr.Adapted {
				rec.AdaptableUnitAdapted++
			}
		case pairOutcomeUnadapted:
			rec.AdaptableUnitTotal++
			rec.AdaptableUnitUnadapted++
		}
		res.Records[pair.TargetCandidateID] = rec
	}

	for cid, rec := range res.Records {
		scoredUnit := rec.AdaptableUnitPassed + failedUnitCounts[cid]
		rec.UnionTestsPassed = rec.StrictE2EPassed + rec.AdaptableUnitPassed
		rec.UnionTestsTotal = rec.StrictE2ETotal + scoredUnit
		if rec.UnionTestsTotal > 0 {
			score := float64(rec.UnionTestsPassed) / float64(rec.UnionTestsTotal)
			rec.UnionScore = &score
		} else {
			rec.UnionScore = nil
			rec.NullReasons = map[string]string{"union_score": "all_pairs_unadapted"}
		}
		res.Records[cid] = rec
	}
	return res, nil
}

func evaluateCrossGradePair(
	ctx context.Context,
	cfg CrossGradeConfig,
	workRoot string,
	idx int,
	pair CrossGradePair,
	targetPart, sourcePart DiffPartition,
	adapter UnitAdapterFunc,
) (CrossGradePairResult, error) {
	pr := CrossGradePairResult{
		TargetCandidateID: pair.TargetCandidateID,
		SourceCandidateID: pair.SourceCandidateID,
		Tier:              pair.Tier,
	}
	pairDir := filepath.Join(workRoot, fmt.Sprintf("pair-%04d-%s-%s-%s", idx, pair.TargetCandidateID, pair.SourceCandidateID, pair.Tier))
	if err := os.MkdirAll(pairDir, 0o755); err != nil {
		return pr, err
	}
	wtDir := filepath.Join(pairDir, "worktree")
	cleanupWT, err := backtestCheckoutAdd(cfg.Repo, wtDir, cfg.BaseSHA)
	if err != nil {
		return pr, fmt.Errorf("create crossgrade worktree: %w", err)
	}
	defer cleanupWT()

	if strings.TrimSpace(targetPart.ProductionPatch) != "" {
		prodPatchPath := filepath.Join(pairDir, "target_prod.patch")
		if err := os.WriteFile(prodPatchPath, []byte(targetPart.ProductionPatch), 0o644); err != nil {
			return pr, err
		}
		if err := applyGitPatch(ctx, wtDir, prodPatchPath); err != nil {
			if pair.Tier == tierStrictE2E {
				pr.Outcome = pairOutcomeStrictFail
			} else {
				pr.Outcome = pairOutcomeUnadapted
			}
			pr.Reason = fmt.Sprintf("apply target production patch: %v", err)
			return pr, nil
		}
		if pair.Tier == tierAdaptableUnit && adapter != nil {
			if err := commitWorktreeBaseline(ctx, wtDir, "target-production"); err != nil {
				return pr, err
			}
		}
	}

	if pair.Tier == tierStrictE2E {
		testPatchPath := filepath.Join(pairDir, "source_e2e.patch")
		if err := os.WriteFile(testPatchPath, []byte(sourcePart.StrictE2EPatch), 0o644); err != nil {
			return pr, err
		}
		if err := applyGitPatch(ctx, wtDir, testPatchPath); err != nil {
			pr.Outcome = pairOutcomeStrictFail
			pr.Reason = fmt.Sprintf("strict patch conflict: %v", err)
			return pr, nil
		}
		exitCode, timedOut, stdout, stderr, err := runCrossGradeShell(ctx, wtDir, cfg.TestCommand, cfg.Timeout)
		if err != nil {
			return pr, err
		}
		if timedOut || exitCode != 0 {
			pr.Outcome = pairOutcomeStrictFail
			pr.Reason = summarizeGateFailure(stderr, stdout, fmt.Sprintf("exit code %d", exitCode))
			return pr, nil
		}
		pr.Outcome = pairOutcomeStrictPass
		return pr, nil
	}

	// TierAdaptableUnit: try verbatim first.
	unitPatchPath := filepath.Join(pairDir, "source_unit.patch")
	if err := os.WriteFile(unitPatchPath, []byte(sourcePart.AdaptableUnitPatch), 0o644); err != nil {
		return pr, err
	}
	var adaptTriggerErr string
	if applyErr := applyGitPatch(ctx, wtDir, unitPatchPath); applyErr != nil {
		adaptTriggerErr = fmt.Sprintf("patch apply failed: %v", applyErr)
	} else {
		if strings.TrimSpace(cfg.Tests.CompileCheckCommand) != "" {
			ccCode, ccTimedOut, ccOut, ccErr, err := runCrossGradeShell(ctx, wtDir, cfg.Tests.CompileCheckCommand, cfg.Timeout)
			if err != nil {
				return pr, err
			}
			if ccTimedOut || ccCode != 0 {
				adaptTriggerErr = summarizeGateFailure(ccErr, ccOut, "compile check failed")
			}
		}
		if adaptTriggerErr == "" {
			exitCode, timedOut, stdout, stderr, err := runCrossGradeShell(ctx, wtDir, cfg.TestCommand, cfg.Timeout)
			if err != nil {
				return pr, err
			}
			if !timedOut && exitCode == 0 {
				pr.Outcome = pairOutcomeUnitPass
				return pr, nil
			}
			if !isCrossGradeCompileFailure(exitCode, stdout, stderr) {
				pr.Outcome = pairOutcomeUnitFail
				pr.Reason = summarizeGateFailure(stderr, stdout, fmt.Sprintf("exit code %d", exitCode))
				return pr, nil
			}
			adaptTriggerErr = summarizeGateFailure(stderr, stdout, "compile error")
		}
	}

	if adapter == nil {
		pr.Outcome = pairOutcomeUnadapted
		pr.Reason = adaptTriggerErr
		return pr, nil
	}

	if err := adapter(ctx, wtDir, buildUnitAdapterPrompt(sourcePart, targetPart, adaptTriggerErr)); err != nil {
		pr.Outcome = pairOutcomeUnadapted
		pr.Reason = fmt.Sprintf("unit_adapter failed: %v", err)
		return pr, nil
	}

	// Guardrail 1: zero bytes changed outside testGlobs.
	testGlobs := cfg.Tests.TestGlobs
	if len(testGlobs) == 0 {
		testGlobs = defaultTestGlobs
	}
	violations, err := checkPathFence(wtDir, testGlobs, false)
	if err != nil {
		return pr, err
	}
	if len(violations) > 0 {
		pr.Outcome = pairOutcomeUnadapted
		pr.Reason = fmt.Sprintf("guardrail 1 violated (non-test files edited): %s", strings.Join(violations, ", "))
		return pr, nil
	}

	adaptedPatch, err := captureWorktreeDiff(ctx, wtDir)
	if err != nil {
		return pr, err
	}
	if len(adaptedPatch) == 0 {
		pr.Outcome = pairOutcomeUnadapted
		pr.Reason = "unit_adapter produced empty diff"
		return pr, nil
	}

	// Guardrail 2 (anti-cheat): adapted test patch must fail on bare base_sha.
	adaptedPatchFile := filepath.Join(pairDir, "adapted_unit.patch")
	if err := os.WriteFile(adaptedPatchFile, adaptedPatch, 0o644); err != nil {
		return pr, err
	}
	baseWT := filepath.Join(pairDir, "base-proof-wt")
	cleanupBase, err := backtestCheckoutAdd(cfg.Repo, baseWT, cfg.BaseSHA)
	if err != nil {
		return pr, fmt.Errorf("create guardrail-2 worktree: %w", err)
	}
	defer cleanupBase()

	if err := applyGitPatch(ctx, baseWT, adaptedPatchFile); err != nil {
		pr.Outcome = pairOutcomeUnadapted
		pr.Reason = fmt.Sprintf("guardrail 2 patch apply failed on base_sha: %v", err)
		return pr, nil
	}
	baseCode, baseTimedOut, _, _, err := runCrossGradeShell(ctx, baseWT, cfg.TestCommand, cfg.Timeout)
	if err != nil {
		return pr, err
	}
	if !baseTimedOut && baseCode == 0 {
		pr.Outcome = pairOutcomeUnadapted
		pr.Reason = "guardrail 2 violated: adapted test passed on bare base_sha (vacuous rewrite)"
		return pr, nil
	}

	// Guardrail 3: adapted test compiles and runs against target.production.patch.
	if strings.TrimSpace(cfg.Tests.CompileCheckCommand) != "" {
		ccCode, ccTimedOut, ccOut, ccErr, err := runCrossGradeShell(ctx, wtDir, cfg.Tests.CompileCheckCommand, cfg.Timeout)
		if err != nil {
			return pr, err
		}
		if ccTimedOut || ccCode != 0 {
			pr.Outcome = pairOutcomeUnadapted
			pr.Reason = summarizeGateFailure(ccErr, ccOut, "adapted test failed compile check")
			return pr, nil
		}
	}
	finalCode, finalTimedOut, finalOut, finalErr, err := runCrossGradeShell(ctx, wtDir, cfg.TestCommand, cfg.Timeout)
	if err != nil {
		return pr, err
	}
	if finalCode != 0 && isCrossGradeCompileFailure(finalCode, finalOut, finalErr) {
		pr.Outcome = pairOutcomeUnadapted
		pr.Reason = summarizeGateFailure(finalErr, finalOut, "adapted test still failed to compile")
		return pr, nil
	}

	pr.Adapted = true
	pr.AdaptationPatch = adaptedPatchFile
	if !finalTimedOut && finalCode == 0 {
		pr.Outcome = pairOutcomeUnitPass
	} else {
		pr.Outcome = pairOutcomeUnitFail
		pr.Reason = summarizeGateFailure(finalErr, finalOut, fmt.Sprintf("exit code %d", finalCode))
	}
	return pr, nil
}

func applyGitPatch(ctx context.Context, wtDir, patchFile string) error {
	cmd := exec.CommandContext(ctx, "git", "-C", wtDir, "apply", "--whitespace=nowarn", patchFile)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func commitWorktreeBaseline(ctx context.Context, wtDir, msg string) error {
	cmds := [][]string{
		{"add", "-A"},
		{"-c", "user.name=tillr-trace", "-c", "user.email=tillr-trace@local", "commit", "--no-gpg-sign", "-m", msg},
	}
	for _, args := range cmds {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", wtDir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("git %v in %s: %w (%s)", args, wtDir, err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

func captureWorktreeDiff(ctx context.Context, wtDir string) ([]byte, error) {
	if out, err := exec.CommandContext(ctx, "git", "-C", wtDir, "add", "-N", ".").CombinedOutput(); err != nil {
		return nil, fmt.Errorf("git add -N: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	cmd := exec.CommandContext(ctx, "git", "-C", wtDir, "diff", "--binary", "HEAD")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("git diff HEAD: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

func runCrossGradeShell(ctx context.Context, wtDir, command string, timeout time.Duration) (exitCode int, timedOut bool, stdout, stderr []byte, err error) {
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "sh", "-c", command)
	cmd.Dir = wtDir
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	runErr := cmd.Run()
	if runCtx.Err() == context.DeadlineExceeded {
		return -1, true, outBuf.Bytes(), errBuf.Bytes(), nil
	}
	if runErr == nil {
		return 0, false, outBuf.Bytes(), errBuf.Bytes(), nil
	}
	var exitErr *exec.ExitError
	if errors.As(runErr, &exitErr) {
		return exitErr.ExitCode(), false, outBuf.Bytes(), errBuf.Bytes(), nil
	}
	return -1, false, outBuf.Bytes(), errBuf.Bytes(), fmt.Errorf("exec %q: %w", command, runErr)
}

func isCrossGradeCompileFailure(exitCode int, stdout, stderr []byte) bool {
	if exitCode == 0 {
		return false
	}
	combined := strings.ToLower(string(stdout) + "\n" + string(stderr))
	for _, ind := range []string{
		"[build failed]",
		"[setup failed]",
		"syntax error",
		"syntaxerror:",
		"indentationerror:",
		"undefined:",
		"cannot use ",
		"does not implement",
		"imported and not used",
		"error[e",
		"cannot find module",
	} {
		if strings.Contains(combined, ind) {
			return true
		}
	}
	return false
}

func buildUnitAdapterPrompt(sourcePart, targetPart DiffPartition, errText string) string {
	var b strings.Builder
	b.WriteString("Adapt the failing unit test file(s) to match the target implementation's signatures.\n")
	b.WriteString("Rules: edit ONLY test files; preserve the test's defect-catching assertion.\n\n")
	b.WriteString("Error:\n" + errText + "\n\n")
	b.WriteString("Target production diff:\n" + targetPart.ProductionPatch + "\n\n")
	b.WriteString("Source unit test diff:\n" + sourcePart.AdaptableUnitPatch + "\n")
	return b.String()
}
