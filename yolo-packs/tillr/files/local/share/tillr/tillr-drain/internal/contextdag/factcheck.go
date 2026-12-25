package contextdag

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr/packsync"
)

// DefaultMaxFactCheckDiffBytes is the 32 KiB inline candidate diff cap for
// review and compliance briefs.
const DefaultMaxFactCheckDiffBytes = 32 * 1024

// FactCheckInput configures deterministic preflight fact-checking for review and compliance.
type FactCheckInput struct {
	RepoRoot              string
	CacheRoot             string // optional; defaults to RepoRoot
	BaseSHA               string
	HeadSHA               string
	ChangedPaths          []string
	CandidateTexts        []string
	CandidateDiff         string
	MaxDiffBytes          int // optional; defaults to DefaultMaxFactCheckDiffBytes (32 KiB)
	RulingsRoadmap        string
	SkipRulingsRoadmap    bool
	AlwaysCheckPackMirror bool
	PackMirrorCheck       func(ctx context.Context, repoRoot string) (ok bool, summary string)
}

// SHAAncestryCheck records whether a cited commit SHA is an ancestor of HeadSHA.
type SHAAncestryCheck struct {
	SHA        string
	IsAncestor bool
	Detail     string
}

// PackMirrorStatus records the deterministic pack-mirror parity check result.
type PackMirrorStatus struct {
	Checked bool
	OK      bool
	Summary string
}

// FactCheckReport holds the structured and rendered deterministic preflight report.
type FactCheckReport struct {
	CheckedPaths   []string
	MissingPaths   []string
	AncestryChecks []SHAAncestryCheck
	PackMirror     PackMirrorStatus
	RulingsRoadmap string
	InlineDiff     string
	DiffTruncated  bool
	TotalDiffBytes int
	Rendered       string
}

var (
	mdLinkTargetRe = regexp.MustCompile(`\]\(([^)\s]+)\)`)
	backtickPathRe = regexp.MustCompile("`([A-Za-z0-9._-]+(?:/[A-Za-z0-9._-]+)+(?:#[A-Za-z0-9._-]+)?)`")
	// An explicit "commit " or "sha:"/"sha=" marker makes any hex run a SHA, even
	// all-digit ones (a 10-char prefix is all digits about 0.8% of the time).
	explicitSHARe = regexp.MustCompile(`(?i)(?:commit\s+|sha[:=\s]+)([0-9a-f]{7,40})\b`)
	// A bare backtick-wrapped hex run is only a SHA when it is not all digits:
	// backticked numbers, dates and byte counts are not commit citations.
	backtickSHARe = regexp.MustCompile("(?i)`([0-9a-f]{7,40})(?:`|\\b)")
)

// BuildFactCheckReport generates a deterministic preflight report covering path existence,
// git merge-base --is-ancestor checks for cited SHAs, pack-mirror parity, docs:rulings-roadmap,
// and bounded inline candidate.diff.
func BuildFactCheckReport(ctx context.Context, in FactCheckInput) (FactCheckReport, error) {
	var out FactCheckReport
	maxDiff := in.MaxDiffBytes
	if maxDiff <= 0 {
		maxDiff = DefaultMaxFactCheckDiffBytes
	}

	// 1. Path existence checks.
	candidates := collectFactCheckPaths(in.ChangedPaths, in.CandidateTexts)
	for _, p := range candidates {
		out.CheckedPaths = append(out.CheckedPaths, p)
		if in.RepoRoot == "" {
			continue
		}
		if _, err := os.Stat(filepath.Join(in.RepoRoot, filepath.FromSlash(p))); err != nil {
			out.MissingPaths = append(out.MissingPaths, p)
		}
	}

	// 2. Cited SHA ancestry checks.
	headRef := strings.TrimSpace(in.HeadSHA)
	if headRef == "" {
		headRef = "HEAD"
	}
	if in.RepoRoot != "" {
		shas := collectCitedSHAs(in.CandidateTexts, in.BaseSHA, in.HeadSHA)
		for _, sha := range shas {
			out.AncestryChecks = append(out.AncestryChecks, checkSHAAncestry(ctx, in.RepoRoot, sha, headRef))
		}
	}

	// 3. Pack-mirror parity check when tillr* or pack files changed (or forced).
	if in.RepoRoot != "" && (in.AlwaysCheckPackMirror || touchesPackMirrorPaths(in.ChangedPaths)) {
		if in.PackMirrorCheck != nil {
			ok, summary := in.PackMirrorCheck(ctx, in.RepoRoot)
			out.PackMirror = PackMirrorStatus{Checked: true, OK: ok, Summary: summary}
		} else {
			out.PackMirror = checkPackMirrorParity(in.RepoRoot)
		}
	}

	// 4. docs:rulings-roadmap digest.
	out.RulingsRoadmap = strings.TrimSpace(in.RulingsRoadmap)
	if !in.SkipRulingsRoadmap && out.RulingsRoadmap == "" && in.RepoRoot != "" {
		cacheRoot := in.CacheRoot
		if cacheRoot == "" {
			cacheRoot = in.RepoRoot
		}
		if snap, err := LoadOrBuildRulingsRoadmap(ctx, cacheRoot, in.RepoRoot, in.HeadSHA); err == nil {
			out.RulingsRoadmap = strings.TrimSpace(snap.Body)
		}
	}

	// 5. Bounded inline candidate diff.
	if diff := strings.TrimRight(in.CandidateDiff, "\n"); diff != "" {
		out.TotalDiffBytes = len(diff)
		if len(diff) <= maxDiff {
			out.InlineDiff = diff
		} else {
			out.InlineDiff = truncateUTF8Bytes(diff, maxDiff)
			out.DiffTruncated = true
		}
	}

	out.Rendered = renderFactCheckReport(out, headRef)
	return out, nil
}

func collectFactCheckPaths(changedPaths, texts []string) []string {
	seen := make(map[string]bool)
	var out []string
	add := func(raw string) {
		raw = strings.TrimSpace(raw)
		if raw == "" || strings.Contains(raw, "://") || strings.HasPrefix(raw, "#") || strings.HasPrefix(raw, "mailto:") {
			return
		}
		if base, _, ok := strings.Cut(raw, "#"); ok {
			raw = base
		}
		raw = strings.TrimPrefix(filepath.ToSlash(raw), "./")
		if raw == "" || raw == "." || strings.Contains(raw, "..") || strings.HasPrefix(raw, "/") {
			return
		}
		if !seen[raw] {
			seen[raw] = true
			out = append(out, raw)
		}
	}

	for _, p := range changedPaths {
		add(p)
	}
	for _, txt := range texts {
		for _, m := range mdLinkTargetRe.FindAllStringSubmatch(txt, -1) {
			if len(m) == 2 && isPlausibleRepoPath(m[1]) {
				add(m[1])
			}
		}
		for _, m := range backtickPathRe.FindAllStringSubmatch(txt, -1) {
			if len(m) == 2 && isPlausibleRepoPath(m[1]) {
				add(m[1])
			}
		}
	}
	sort.Strings(out)
	return out
}

func isPlausibleRepoPath(raw string) bool {
	if strings.Contains(raw, "://") || strings.HasPrefix(raw, "#") || strings.Contains(raw, "*") || strings.Contains(raw, "<") {
		return false
	}
	base, _, _ := strings.Cut(raw, "#")
	base = strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(base)), "./")
	if base == "" || strings.HasPrefix(base, "/") {
		return false
	}
	for _, prefix := range []string{"docs/", "tools/", "config/", "yolo-packs/", "bin/", ".agents/", ".github/"} {
		if strings.HasPrefix(base, prefix) {
			return true
		}
	}
	return false
}

func collectCitedSHAs(texts []string, baseSHA, headSHA string) []string {
	seen := make(map[string]bool)
	if baseSHA != "" {
		seen[strings.ToLower(baseSHA)] = true
	}
	if headSHA != "" {
		seen[strings.ToLower(headSHA)] = true
	}
	var out []string
	add := func(sha string) {
		sha = strings.ToLower(sha)
		if seen[sha] {
			return
		}
		seen[sha] = true
		out = append(out, sha)
	}
	for _, txt := range texts {
		for _, m := range explicitSHARe.FindAllStringSubmatch(txt, -1) {
			if len(m) == 2 {
				add(m[1])
			}
		}
		for _, m := range backtickSHARe.FindAllStringSubmatch(txt, -1) {
			if len(m) == 2 && !isAllDigits(m[1]) {
				add(m[1])
			}
		}
	}
	sort.Strings(out)
	return out
}

func isAllDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func checkSHAAncestry(ctx context.Context, repoRoot, sha, headRef string) SHAAncestryCheck {
	revCmd := exec.CommandContext(ctx, "git", "-C", repoRoot, "rev-parse", "--verify", sha+"^{commit}")
	if err := revCmd.Run(); err != nil {
		return SHAAncestryCheck{SHA: sha, IsAncestor: false, Detail: "commit not found"}
	}
	cmd := exec.CommandContext(ctx, "git", "-C", repoRoot, "merge-base", "--is-ancestor", sha, headRef)
	err := cmd.Run()
	if err == nil {
		return SHAAncestryCheck{SHA: sha, IsAncestor: true, Detail: "ancestor of " + shortSHA(headRef)}
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return SHAAncestryCheck{SHA: sha, IsAncestor: false, Detail: "not an ancestor of " + shortSHA(headRef)}
	}
	return SHAAncestryCheck{SHA: sha, IsAncestor: false, Detail: err.Error()}
}

func touchesPackMirrorPaths(paths []string) bool {
	for _, p := range paths {
		norm := strings.TrimPrefix(filepath.ToSlash(p), "./")
		if strings.HasPrefix(norm, "tools/tillr") || strings.HasPrefix(norm, "yolo-packs/tillr/") {
			return true
		}
	}
	return false
}

func checkPackMirrorParity(repoRoot string) PackMirrorStatus {
	packCopy := filepath.Join(repoRoot, "yolo-packs", "tillr", "files", "local", "share", "tillr")
	if info, err := os.Stat(packCopy); err != nil || !info.IsDir() {
		return PackMirrorStatus{Checked: false, OK: true, Summary: "skipped (no yolo-packs/tillr mirror in repo)"}
	}
	var buf bytes.Buffer
	if err := packsync.CaseTreeMatchesSource(repoRoot, false, &buf); err != nil {
		return PackMirrorStatus{Checked: true, OK: false, Summary: strings.TrimSpace(err.Error())}
	}
	if err := packsync.CaseBytes(repoRoot, false, &buf); err != nil {
		return PackMirrorStatus{Checked: true, OK: false, Summary: strings.TrimSpace(err.Error())}
	}
	return PackMirrorStatus{Checked: true, OK: true, Summary: "pass (pack mirror matches tools/tillr*)"}
}

func renderFactCheckReport(r FactCheckReport, headRef string) string {
	var b strings.Builder
	b.WriteString("### Deterministic Fact-Check Preflight (`fact_check_report`)\n\n")
	fmt.Fprintf(&b, "- Paths checked: %d (missing: %d)\n", len(r.CheckedPaths), len(r.MissingPaths))
	if len(r.MissingPaths) > 0 {
		b.WriteString("  - Missing paths: ")
		for i, p := range r.MissingPaths {
			if i > 0 {
				b.WriteString(", ")
			}
			fmt.Fprintf(&b, "`%s`", p)
		}
		b.WriteByte('\n')
	}

	if len(r.AncestryChecks) == 0 {
		b.WriteString("- Cited SHAs checked: 0\n")
	} else {
		nonAnc := 0
		for _, a := range r.AncestryChecks {
			if !a.IsAncestor {
				nonAnc++
			}
		}
		fmt.Fprintf(&b, "- Cited SHAs checked against `%s`: %d (non-ancestor/missing: %d)\n", shortSHA(headRef), len(r.AncestryChecks), nonAnc)
		for _, a := range r.AncestryChecks {
			if !a.IsAncestor {
				fmt.Fprintf(&b, "  - `%s`: %s\n", a.SHA, a.Detail)
			}
		}
	}

	if r.PackMirror.Checked {
		status := "pass"
		if !r.PackMirror.OK {
			status = "FAIL"
		}
		fmt.Fprintf(&b, "- Pack mirror parity (`pack-mirror --check`): %s (%s)\n", status, r.PackMirror.Summary)
	}

	if r.InlineDiff != "" {
		b.WriteString("\n### Candidate Diff (bounded inline)\n\n```diff\n")
		b.WriteString(r.InlineDiff)
		b.WriteString("\n```\n")
		if r.DiffTruncated {
			fmt.Fprintf(&b, "... [diff truncated: showed %d of %d bytes]\n", len(r.InlineDiff), r.TotalDiffBytes)
		}
	}

	return b.String()
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 0 {
		return ""
	}
	out := s[:maxBytes]
	for len(out) > 0 && !isValidUTF8Prefix(out) {
		out = out[:len(out)-1]
	}
	return out
}

func isValidUTF8Prefix(s string) bool {
	return len([]rune(s)) >= 0 && strings.ToValidUTF8(s, "") == s
}
