package reviewcheck

import (
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/diffreview"
	"github.com/mschulkind-oss/tillr/packmirror"
)

// CategoryMissingTest is the landing-review finding category D-RJ3 limits.
const CategoryMissingTest = "missing-test"

var landingCategories = map[string]bool{
	"accidental": true, "removed-check": true, "secret": true, "bug": true,
	CategoryMissingTest: true, "message-mismatch": true, "unrelated": true,
	"criterion-not-met": true, "criterion": true,
}

// LandingInput is what the loop fills into the in-scope landing-review brief.
type LandingInput struct {
	diffreview.BriefInput
	// ProgramChanged records that a program or test path changed (D-RJ3).
	ProgramChanged bool
	ChangedPaths   []string
	// FactCheckReport and RulingsRoadmap carry deterministic preflight context.
	FactCheckReport string
	RulingsRoadmap  string
	ContextDAG      bool
	// RequestWordsSuffix, when non-empty, appends the byte-counted saved request words
	// section at the very end of the brief.
	RequestWordsSuffix string
}

const exemptRule = `

## Missing tests on configuration, pack, skill and prose paths (D-RJ3)

Configuration, pack, skill and prose paths (Markdown, TOML, JSON, YAML and text files,
config/, .agents/skills/, yolo-packs/, AGENTS.md and .tillr.toml) need no test. Do not
raise missing-test on them unless program behavior changed in this candidate or a
criterion above asks for a test. The loop discards a missing-test finding on such a path.`

// LandingBrief builds the in-scope landing-review brief: the diff-review brief plus the
// explicit D-RJ3 exemption, and any saved request words suffix at the very end.
func LandingBrief(in LandingInput) string {
	var b strings.Builder
	b.WriteString(diffreview.Brief(in.BriefInput))
	b.WriteString(exemptRule)
	b.WriteByte('\n')
	appendContextPreflight(&b, in.FactCheckReport, in.RulingsRoadmap, in.ContextDAG)
	if in.RequestWordsSuffix != "" {
		b.WriteString(in.RequestWordsSuffix)
	}
	return b.String()
}

var exemptExt = map[string]bool{".md": true, ".toml": true, ".json": true, ".yaml": true, ".yml": true, ".txt": true}

var exemptPrefixes = []string{"config/", ".agents/skills/", "yolo-packs/"}

// ExemptFromMissingTest reports whether a path is configuration, pack, skill or prose
// (D-RJ3): Go source never is, even under a pack mirror.
func ExemptFromMissingTest(p string) bool {
	p = path.Clean(p)
	if strings.HasSuffix(p, ".go") {
		return false
	}
	if exemptExt[strings.ToLower(path.Ext(p))] || p == "AGENTS.md" || p == ".tillr.toml" {
		return true
	}
	for _, pre := range exemptPrefixes {
		if strings.HasPrefix(p, pre) {
			return true
		}
	}
	return false
}

var testWord = regexp.MustCompile(`(?i)\btests?\b|\bTest[A-Z]\w*`)

// CriteriaRequireTest reports whether any criterion asks for a test.
func CriteriaRequireTest(criteria []diffreview.Criterion) bool {
	for _, c := range criteria {
		if testWord.MatchString(c.Text) {
			return true
		}
	}
	return false
}

// LandingFinding is one finding of a landing-review verdict.
type LandingFinding struct {
	Category string `json:"category"`
	Path     string `json:"path"`
	Line     int    `json:"line"`
	What     string `json:"what"`
	Why      string `json:"why"`
}

// CriterionResult is the reviewer's decision on one criterion.
type CriterionResult struct {
	ID     string `json:"id"`
	Status string `json:"status"` // met, not-met or undecided
}

// PathRead marks a changed path read or not read.
type PathRead struct {
	Path string `json:"path"`
	Read bool   `json:"read"`
}

// LandingVerdict is the decoded landing-review verdict.
type LandingVerdict struct {
	Outcome  string            `json:"outcome"` // pass, objection or cannot-judge
	Criteria []CriterionResult `json:"criteria"`
	Findings []LandingFinding  `json:"findings"`
	Paths    []PathRead        `json:"paths"`
}

// ValidateLanding decodes a landing verdict strictly and applies D-RJ3: a missing-test
// finding on an exempt path is dropped (and returned) unless program behavior changed or
// a criterion requires a test. An objection left with no finding and no unmet criterion
// becomes a pass.
func ValidateLanding(raw []byte, in LandingInput) (v LandingVerdict, dropped []LandingFinding, err error) {
	if err = strictDecode(raw, &v); err != nil {
		return v, nil, err
	}
	switch v.Outcome {
	case OutcomePass, OutcomeObjection, "cannot-judge":
	default:
		return v, nil, fmt.Errorf("outcome %q is not pass, objection or cannot-judge", v.Outcome)
	}
	byID := map[string]string{}
	for _, c := range v.Criteria {
		switch c.Status {
		case "met", "not-met", "undecided":
		default:
			return v, nil, fmt.Errorf("criterion %s: status %q is not met, not-met or undecided", c.ID, c.Status)
		}
		byID[c.ID] = c.Status
	}
	for _, c := range in.Criteria {
		if _, ok := byID[c.ID]; !ok {
			return v, nil, fmt.Errorf("criterion %s has no entry", c.ID)
		}
	}
	read := map[string]bool{}
	for _, p := range v.Paths {
		read[path.Clean(p.Path)] = p.Read
	}
	allRead := true
	for _, p := range in.ChangedPaths {
		clean := path.Clean(p)
		if isGeneratedWebDistPath(clean) {
			continue
		}
		r, ok := read[clean]
		if !ok {
			return v, nil, fmt.Errorf("changed path %s is not marked read or not read", p)
		}
		allRead = allRead && r
	}
	allowMissingTest := in.ProgramChanged || CriteriaRequireTest(in.Criteria)
	kept := v.Findings[:0:0]
	for i, f := range v.Findings {
		if !landingCategories[f.Category] {
			return v, nil, fmt.Errorf("finding %d: category %q is not in the closed list", i+1, f.Category)
		}
		if strings.TrimSpace(f.Path) == "" || strings.TrimSpace(f.What) == "" || strings.TrimSpace(f.Why) == "" {
			return v, nil, fmt.Errorf("finding %d: path, what and why are required", i+1)
		}
		if f.Category == CategoryMissingTest && !allowMissingTest && ExemptFromMissingTest(f.Path) {
			dropped = append(dropped, f)
			continue
		}
		kept = append(kept, f)
	}
	v.Findings = kept
	unmet := len(UnmetCriteria(v)) > 0
	if v.Outcome == OutcomeObjection && len(kept) == 0 && !unmet {
		v.Outcome = OutcomePass
	}
	if v.Outcome == OutcomePass && (len(kept) > 0 || unmet || !allRead) {
		return v, dropped, fmt.Errorf("outcome pass needs every criterion met, no finding and every path read")
	}
	return v, dropped, nil
}

// isGeneratedWebDistPath reports whether a changed path is a built web/dist asset or
// source-digest stamp, which need not appear in the landing review's paths list.
func isGeneratedWebDistPath(clean string) bool {
	return packmirror.IsGeneratedWebDistPath(clean) ||
		strings.Contains(clean, "/web/dist/") ||
		strings.HasSuffix(clean, "/web/dist") ||
		strings.HasSuffix(clean, "/web/dist-source-digest")
}

// UnmetCriteria returns the ids of criteria not marked met.
func UnmetCriteria(v LandingVerdict) []string {
	var ids []string
	for _, c := range v.Criteria {
		if c.Status != "met" {
			ids = append(ids, c.ID)
		}
	}
	return ids
}

// LandingKey is the wording-independent repeat key of a landing objection: the unmet
// criteria and the (category, path) pairs (D-DR10).
func LandingKey(v LandingVerdict) string {
	fs := make([]diffreview.Finding, len(v.Findings))
	for i, f := range v.Findings {
		fs[i] = diffreview.Finding{Category: f.Category, Path: f.Path}
	}
	return "landing:" + diffreview.EvidenceKey(UnmetCriteria(v), fs)
}
