package reviewrules

import (
	"path"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr/settings"
)

// DesignDocumentStyleID is the built-in policy that never applies to companion plans or
// roadmaps, whatever a repository override says (D-RJ1).
const DesignDocumentStyleID = "design-document-style"

// ImplementationPlanStyleID is the built-in policy for companion implementation plans
// (OQ-RJ5, Option A). A repository rulebook with this id overrides it.
const ImplementationPlanStyleID = "implementation-plan-style"

// ConflictAnswerWorkflow is the workflow whose passing check artifact already audited the
// facts of a design on its head (D-RJ6).
const ConflictAnswerWorkflow = "conflict-answer@v1"

// Artifact classes a changed path is sorted into; the first specific match wins (D-RJ2).
const (
	ClassPlan       = "companion-plan"
	ClassRoadmap    = "roadmap"
	ClassLiveDesign = "live-design"
	ClassEvergreen  = "evergreen-doc"
	ClassOther      = "other"
)

// FileChange is one changed path of a candidate. Before is empty for an added file and
// After is empty for a deleted one; contents are needed only for Markdown under docs/.
type FileChange struct {
	Path    string
	Deleted bool
	Before  string
	After   string
}

// CheckArtifact is a recorded check artifact bound to a head commit.
type CheckArtifact struct {
	Workflow string
	HeadSHA  string
	Passed   bool
}

// Candidate is a gated candidate to classify. Revert marks a loop-generated inverse
// commit, which no reader checks.
type Candidate struct {
	Stage     string
	HeadSHA   string
	Files     []FileChange
	Revert    bool
	Artifacts []CheckArtifact
}

// RulebookMatch is one matched rulebook and the files it covers.
type RulebookMatch struct {
	Rulebook Rulebook
	Files    []string
}

// Trigger is a reader that is or is not needed, with the files that caused it.
type Trigger struct {
	Triggered bool
	Files     []string
	// Reason names why a reader is skipped or satisfied.
	Reason string
}

// LandingReview is the final_merge landing-review decision. ProgramChanged records whether
// any program or test path changed, which decides `missing-test` under D-RJ3.
type LandingReview struct {
	Trigger
	ProgramChanged bool
}

// Classification is the routing of one candidate: one compliance run over every matched
// rulebook, at most one landing review, plan readiness review and design fact audit.
type Classification struct {
	Skipped       string
	Classes       map[string]string
	Rulebooks     []RulebookMatch
	Landing       LandingReview
	PlanReadiness Trigger
	DesignAudit   Trigger
}

// ClassifyCandidate routes a candidate deterministically. Rulebooks come from
// LoadLayered and scope from settings.Settings.Review.
func ClassifyCandidate(books []Rulebook, scope settings.Review, c Candidate) Classification {
	out := Classification{Classes: map[string]string{}}
	if c.Revert {
		out.Skipped = "automatic revert"
		return out
	}
	if len(c.Files) == 0 {
		out.Skipped = "empty diff"
		return out
	}
	matched := map[string][]string{}
	var landing, plan, design []string
	for _, f := range c.Files {
		p := path.Clean(f.Path)
		stage := frontmatterStage(f.After)
		class := artifactClass(p, stage)
		out.Classes[p] = class
		if isProgramPath(p) {
			out.Landing.ProgramChanged = true
		}
		if f.Deleted {
			continue
		}
		for _, rb := range books {
			if !rb.appliesAt(c.Stage) || !rb.matchesFile(p, stage) {
				continue
			}
			if rb.ID == DesignDocumentStyleID && (class == ClassPlan || class == ClassRoadmap) {
				continue
			}
			matched[rb.ID] = append(matched[rb.ID], p)
		}
		switch class {
		case ClassPlan:
			if planReady(f) {
				plan = append(plan, p)
			}
		case ClassLiveDesign:
			design = append(design, p)
		}
		if c.Stage == StageFinalMerge && class != ClassPlan && class != ClassLiveDesign && scope.InLandingScope(p) {
			landing = append(landing, p)
		}
	}
	for _, rb := range books {
		if files := matched[rb.ID]; len(files) > 0 {
			sort.Strings(files)
			out.Rulebooks = append(out.Rulebooks, RulebookMatch{Rulebook: rb, Files: files})
		}
	}
	out.Landing.Files = sortedUnique(landing)
	out.Landing.Triggered = len(landing) > 0
	switch {
	case c.Stage != StageFinalMerge:
		out.Landing.Reason = "landing review runs only at final_merge"
	case !out.Landing.Triggered:
		out.Landing.Reason = "no changed path is in landing-review scope"
	}
	out.PlanReadiness.Files = sortedUnique(plan)
	out.PlanReadiness.Triggered = len(plan) > 0
	out.DesignAudit.Files = sortedUnique(design)
	out.DesignAudit.Triggered = len(design) > 0
	if out.DesignAudit.Triggered && conflictAnswerPassed(c) {
		out.DesignAudit.Triggered = false
		out.DesignAudit.Reason = "passing " + ConflictAnswerWorkflow + " check artifact bound to head_sha"
	}
	return out
}

func conflictAnswerPassed(c Candidate) bool {
	for _, a := range c.Artifacts {
		if a.Workflow == ConflictAnswerWorkflow && a.Passed && a.HeadSHA != "" && a.HeadSHA == c.HeadSHA {
			return true
		}
	}
	return false
}

func sortedUnique(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	sort.Strings(in)
	out := in[:1]
	for _, s := range in[1:] {
		if s != out[len(out)-1] {
			out = append(out, s)
		}
	}
	return out
}

// artifactClass sorts one path into its first specific class.
func artifactClass(p, stage string) string {
	if ok, _ := path.Match("docs/design/*-plan.md", p); ok {
		return ClassPlan
	}
	if p == "roadmap.md" || strings.HasSuffix(p, "/roadmap.md") {
		return ClassRoadmap
	}
	if strings.HasPrefix(p, "docs/") && strings.HasSuffix(p, ".md") {
		if strings.HasPrefix(p, "docs/reference/") || stage == "" || strings.EqualFold(stage, "CURRENT") {
			return ClassEvergreen
		}
		return ClassLiveDesign
	}
	return ClassOther
}

// isProgramPath marks program and test source: the tools, tests and bin trees.
func isProgramPath(p string) bool {
	for _, prefix := range []string{"tools/", "tests/", "bin/"} {
		if strings.HasPrefix(p, prefix) {
			return !strings.HasSuffix(p, ".md")
		}
	}
	return false
}

// frontmatterStage returns the `stage:` value of a leading `---` block, or "".
func frontmatterStage(doc string) string {
	if !strings.HasPrefix(doc, "---\n") {
		return ""
	}
	for _, line := range strings.Split(doc[4:], "\n") {
		if line == "---" {
			return ""
		}
		if v, ok := strings.CutPrefix(line, "stage:"); ok {
			return strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	return ""
}

// planReady reports whether a companion-plan change needs the readiness review: it ends
// at stage DECIDED and either entered DECIDED or changed its `## Tasks` section there.
// SKETCH drafts and refreshes that change only the `**Design stamped at:**` line do not.
func planReady(f FileChange) bool {
	if f.Deleted || !strings.EqualFold(frontmatterStage(f.After), "DECIDED") {
		return false
	}
	if !strings.EqualFold(frontmatterStage(f.Before), "DECIDED") {
		return true
	}
	return tasksSection(f.Before) != tasksSection(f.After)
}

// tasksSection returns the text of the `## Tasks` section without stamp lines.
func tasksSection(doc string) string {
	var out []string
	in := false
	for _, line := range strings.Split(doc, "\n") {
		if strings.HasPrefix(line, "## ") {
			in = strings.TrimSpace(strings.TrimPrefix(line, "## ")) == "Tasks"
			continue
		}
		if in && !strings.HasPrefix(strings.TrimSpace(line), "**Design stamped at:**") {
			out = append(out, strings.TrimRight(line, " \t"))
		}
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}
