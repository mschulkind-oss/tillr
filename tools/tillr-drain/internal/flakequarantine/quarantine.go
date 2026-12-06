package flakequarantine

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr/disabledtests"
	"github.com/mschulkind-oss/tillr/settings"
)

const (
	// DefaultPerRunCap is the maximum number of failing tests that may be
	// quarantined in a single proof or gate run (blast-radius cap).
	DefaultPerRunCap = 3
	// DefaultGlobalCap is the maximum total number of active quarantined
	// entries allowed in the tracked disabled-tests list.
	DefaultGlobalCap = 20

	SourcePreGate  = "pre-gate"
	SourcePostGate = "post-gate"
	SourceWorker   = "worker"
	// SourceContradiction marks a test a gate or replay saw pass and fail on the identical
	// unit content key (D-GR21): flaky by definition, so no diff is judged.
	SourceContradiction = "contradiction"

	// FlakeQuarantineEventKind is the store event kind recorded whenever
	// judgment quarantines a failing test or rejects a flake claim.
	FlakeQuarantineEventKind = "drain.flake-quarantined"
	FlakeClaimRejectedKind   = "drain.flake-claim-rejected"
)

// Verdict is the outcome of judging failing tests against a change's diff.
type Verdict string

const (
	VerdictUnrelated           Verdict = "unrelated-flake"
	VerdictCausedByChange      Verdict = "caused-by-change"
	VerdictBlastRadiusExceeded Verdict = "blast-radius-exceeded"
	VerdictGlobalCapExceeded   Verdict = "global-cap-exceeded"
	VerdictUnpinnable          Verdict = "unpinnable"
	VerdictInsufficientDiff    Verdict = "insufficient-diff"
)

// FailingTest describes one pinned failing test case to be judged.
type FailingTest struct {
	Selector  string `json:"selector"`
	CheckID   string `json:"check_id,omitempty"`
	Package   string `json:"package,omitempty"`
	TestName  string `json:"test_name,omitempty"`
	FirstLine string `json:"first_line,omitempty"`
	Output    string `json:"output,omitempty"`
}

// JudgmentInput supplies the change diff, failing tests, and quarantine caps.
type JudgmentInput struct {
	Source             string
	ChangeSHA          string
	ChangedPaths       []string
	CheckReads         map[string][]string
	FailingTests       []FailingTest
	CurrentQuarantined int
	PerRunCap          int
	GlobalCap          int
	WorkerEvidence     string
	Now                time.Time
}

// JudgmentResult records the judgment verdict, evidence, and targets.
type JudgmentResult struct {
	Verdict           Verdict       `json:"verdict"`
	Reason            string        `json:"reason"`
	Source            string        `json:"source"`
	ChangeSHA         string        `json:"change_sha,omitempty"`
	ChangedPaths      []string      `json:"changed_paths,omitempty"`
	QuarantineTargets []FailingTest `json:"quarantine_targets,omitempty"`
	CausedTargets     []FailingTest `json:"caused_targets,omitempty"`
	WorkerEvidence    string        `json:"worker_evidence,omitempty"`
	EvaluatedAt       time.Time     `json:"evaluated_at"`
}

// Judge inspects each failing test against the change's diff and enforces the
// per-run blast-radius cap (<= 3) and global quarantine cap.
func Judge(in JudgmentInput) JudgmentResult {
	now := in.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	perRunCap := in.PerRunCap
	if perRunCap <= 0 {
		perRunCap = DefaultPerRunCap
	}
	globalCap := in.GlobalCap
	if globalCap <= 0 {
		globalCap = DefaultGlobalCap
	}
	res := JudgmentResult{
		Source:         in.Source,
		ChangeSHA:      in.ChangeSHA,
		ChangedPaths:   append([]string(nil), in.ChangedPaths...),
		WorkerEvidence: strings.TrimSpace(in.WorkerEvidence),
		EvaluatedAt:    now.UTC(),
	}
	if len(in.FailingTests) == 0 {
		res.Verdict = VerdictUnpinnable
		res.Reason = "no pinned failing tests to judge"
		return res
	}
	if len(in.FailingTests) > perRunCap {
		res.Verdict = VerdictBlastRadiusExceeded
		res.Reason = fmt.Sprintf("%d failing tests exceed per-run quarantine cap (%d)", len(in.FailingTests), perRunCap)
		return res
	}
	if in.CurrentQuarantined+len(in.FailingTests) > globalCap {
		res.Verdict = VerdictGlobalCapExceeded
		res.Reason = fmt.Sprintf("quarantining %d test(s) would exceed global cap (%d+%d > %d)",
			len(in.FailingTests), in.CurrentQuarantined, len(in.FailingTests), globalCap)
		return res
	}
	if len(in.ChangedPaths) == 0 {
		res.Verdict = VerdictInsufficientDiff
		res.Reason = "no changed paths available to judge causality against the change"
		return res
	}

	var caused []FailingTest
	for _, ft := range in.FailingTests {
		sel := strings.TrimSpace(ft.Selector)
		if sel == "" || !disabledtests.ValidSelector(sel) {
			res.Verdict = VerdictUnpinnable
			res.Reason = fmt.Sprintf("failure %q is not a valid pinned test selector", ft.Selector)
			return res
		}
		lowerFirst := strings.ToLower(ft.FirstLine)
		lowerOut := strings.ToLower(ft.Output)
		if strings.Contains(lowerFirst, "[build failed]") || strings.Contains(lowerOut, "[build failed]") ||
			strings.Contains(lowerFirst, "[setup failed]") || strings.Contains(lowerOut, "[setup failed]") {
			res.Verdict = VerdictUnpinnable
			res.Reason = fmt.Sprintf("failure %s is a build/setup error, not an isolated test flake", sel)
			return res
		}
		var reads []string
		if in.CheckReads != nil && ft.CheckID != "" {
			reads = in.CheckReads[ft.CheckID]
		}
		if why := causalityReason(ft, in.ChangedPaths, reads); why != "" {
			caused = append(caused, ft)
			if res.Reason == "" {
				res.Reason = why
			}
		}
	}
	if len(caused) > 0 {
		res.Verdict = VerdictCausedByChange
		res.CausedTargets = caused
		return res
	}

	res.Verdict = VerdictUnrelated
	res.QuarantineTargets = append([]FailingTest(nil), in.FailingTests...)
	sels := make([]string, 0, len(in.FailingTests))
	for _, ft := range in.FailingTests {
		sels = append(sels, ft.Selector)
	}
	res.Reason = fmt.Sprintf("changed paths [%s] are unrelated to failing test(s) [%s]",
		strings.Join(in.ChangedPaths, ", "), strings.Join(sels, ", "))
	return res
}

func causalityReason(ft FailingTest, changedPaths, checkReads []string) string {
	g, isGo := disabledtests.ParseGoSelector(ft.Selector)
	if isGo {
		mod := filepath.ToSlash(strings.TrimSpace(g.Module))
		pkgTail := goPkgTail(mod, g.Package)
		for _, raw := range changedPaths {
			p := filepath.ToSlash(strings.TrimSpace(raw))
			if p == "" {
				continue
			}
			// Gate infrastructure or dependency manifests can affect any test.
			if p == "go.mod" || p == "go.sum" || p == ".tillr.toml" || strings.HasPrefix(p, "tools/gate/") {
				return fmt.Sprintf("change modifies shared gate/manifest path %s which can affect %s", p, ft.Selector)
			}
			if mod != "" && mod != "." {
				if p == mod+"/go.mod" || p == mod+"/go.sum" {
					return fmt.Sprintf("change modifies module manifest %s for %s", p, ft.Selector)
				}
				if p == mod || strings.HasPrefix(p, mod+"/") {
					// A *_test.go file in a different subpackage cannot break this test.
					if strings.HasSuffix(p, "_test.go") && pkgTail != "" {
						rel := strings.TrimPrefix(p, mod+"/")
						relDir := filepath.ToSlash(filepath.Dir(rel))
						if relDir == "." {
							relDir = ""
						}
						if relDir != pkgTail {
							continue
						}
					}
					return fmt.Sprintf("change touches %s inside module %s of failing test %s", p, mod, ft.Selector)
				}
			} else if pkgTail != "" && (p == pkgTail || strings.HasPrefix(p, pkgTail+"/")) {
				return fmt.Sprintf("change touches %s in package %s of failing test %s", p, pkgTail, ft.Selector)
			}
		}
	} else {
		// Non-Go whole check selector: check declared reads.
		if len(checkReads) == 0 {
			checkReads = []string{"."}
		}
		for _, p := range changedPaths {
			if fixer.ReadsCoverPath(checkReads, p) {
				return fmt.Sprintf("change touches %s which is read by %s", p, ft.Selector)
			}
		}
	}
	// Also check if the failure output directly names any changed file's basename.
	for _, raw := range changedPaths {
		p := filepath.ToSlash(strings.TrimSpace(raw))
		base := filepath.Base(p)
		if base == "" || base == "." {
			continue
		}
		if strings.HasSuffix(base, ".go") || strings.HasSuffix(base, ".ts") || strings.HasSuffix(base, ".js") {
			if strings.Contains(ft.FirstLine, base) || strings.Contains(ft.Output, base) {
				return fmt.Sprintf("failure output references changed file %s", p)
			}
		}
	}
	// If checkReads is narrower than ["."], any hit is suspicious.
	if len(checkReads) > 0 && !(len(checkReads) == 1 && checkReads[0] == ".") {
		for _, p := range changedPaths {
			if fixer.ReadsCoverPath(checkReads, p) {
				return fmt.Sprintf("change touches %s covered by check reads for %s", p, ft.Selector)
			}
		}
	}
	return ""
}

func goPkgTail(mod, pkg string) string {
	pkg = strings.TrimSpace(pkg)
	if pkg == "" {
		return ""
	}
	modBase := filepath.Base(mod)
	if modBase != "" && modBase != "." {
		if idx := strings.Index(pkg, "/"+modBase+"/"); idx >= 0 {
			return pkg[idx+len("/"+modBase+"/"):]
		}
		if strings.HasSuffix(pkg, "/"+modBase) || pkg == modBase {
			return ""
		}
	}
	return ""
}

// CountQuarantined returns the number of entries currently in disabled-tests.json
// at commit (or working tree root if commit is empty).
func CountQuarantined(ctx context.Context, root, commit string) int {
	if root == "" {
		return 0
	}
	if commit == "" {
		cfg, err := settings.Read(root)
		if err != nil {
			return 0
		}
		list, err := disabledtests.Load(filepath.Join(root, filepath.FromSlash(cfg.DisabledTestsPath())))
		if err != nil {
			return 0
		}
		return len(list.Disabled)
	}
	relPath := (settings.Settings{}).DisabledTestsPath()
	if cfg, err := settings.Read(root); err == nil {
		relPath = cfg.DisabledTestsPath()
	}
	cmd := exec.CommandContext(ctx, "git", "-C", root, "show", commit+":"+filepath.ToSlash(relPath))
	raw, err := cmd.Output()
	if err != nil {
		return 0
	}
	list, err := disabledtests.Parse(raw)
	if err != nil {
		return 0
	}
	return len(list.Disabled)
}
