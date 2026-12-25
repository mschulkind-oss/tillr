package reviewcheck

import (
	"fmt"
	"strings"
)

// Plan-readiness check kinds (OQ-RJ3, D-RJ5).
const (
	CheckCoverage    = "coverage"
	CheckAfterOrder  = "after-order"
	CheckQuestion    = "question-hold"
	CheckVerify      = "verify-command"
	CheckTestability = "criterion-testability"
)

var planChecks = map[string]bool{CheckCoverage: true, CheckAfterOrder: true, CheckQuestion: true, CheckVerify: true, CheckTestability: true}

// PlanInput is what the loop fills into the companion-plan readiness brief.
type PlanInput struct {
	PlanPath, PlanText   string
	TopicPath, TopicText string
	// OpenQuestions are the ids of the OQ-* rows still open in the topic document.
	OpenQuestions   []string
	VerdictPath     string
	FactCheckReport string
	RulingsRoadmap  string
	ContextDAG      bool
}

const planInstructions = `You are checking a companion implementation plan that has become ready to dispatch
(stage: DECIDED). You did not write it. Nothing you do may change this worktree.

Check only these five things, each a finding check:
- coverage: every settled part of the topic document is covered by some task;
- after-order: each task's After edges name the tasks it needs, in a valid order;
- question-hold: a task whose contract depends on an open OQ-* question lists it
  under Waits on questions, and a task that does not depend on one does not;
- verify-command: each Verify command is targeted and hermetic;
- criterion-testability: each criterion can be tested.

Do not critique the design, the scope or the wording. Write your verdict to the file
named below as one JSON object with this exact schema (do not add extra keys):
{"outcome": "pass"|"objection",
 "findings": [{"task": "<task>", "check": "<check>", "section": "<section>", "question": "<question>", "why": "<why>"}]}
"section" names the uncovered settled section (coverage) and "question" the open OQ id
(question-hold); leave the other empty (""). An objection carries at least one finding;
a pass carries none ("findings": []).`

// PlanBrief builds the companion-plan readiness review prompt.
func PlanBrief(in PlanInput) string {
	var b strings.Builder
	b.WriteString(planInstructions)
	fmt.Fprintf(&b, "\n\n## Files\n\n- Plan: %s\n- Topic: %s\n- Verdict file: %s\n", in.PlanPath, in.TopicPath, in.VerdictPath)
	b.WriteString("\n## Open questions\n\n")
	if len(in.OpenQuestions) == 0 {
		b.WriteString("None.\n")
	}
	for _, q := range in.OpenQuestions {
		fmt.Fprintf(&b, "- %s\n", q)
	}
	fmt.Fprintf(&b, "\n## Plan\n\n```text\n%s\n```\n\n## Topic\n\n```text\n%s\n```\n", strings.TrimRight(in.PlanText, "\n"), strings.TrimRight(in.TopicText, "\n"))
	appendContextPreflight(&b, in.FactCheckReport, in.RulingsRoadmap, in.ContextDAG)
	return b.String()
}

// PlanFinding is one finding of a plan-readiness verdict.
type PlanFinding struct {
	Task     string `json:"task"`
	Check    string `json:"check"`
	Section  string `json:"section"`
	Question string `json:"question"`
	Why      string `json:"why"`
}

// PlanVerdict is the decoded plan-readiness verdict.
type PlanVerdict struct {
	Outcome  string        `json:"outcome"`
	Findings []PlanFinding `json:"findings"`
}

// ValidatePlan decodes a plan-readiness verdict strictly.
func ValidatePlan(raw []byte, in PlanInput) (PlanVerdict, error) {
	var v PlanVerdict
	if err := strictDecode(raw, &v); err != nil {
		return v, err
	}
	if err := checkOutcome(v.Outcome, len(v.Findings)); err != nil {
		return v, err
	}
	open := map[string]bool{}
	for _, q := range in.OpenQuestions {
		open[q] = true
	}
	for i, f := range v.Findings {
		at := fmt.Sprintf("finding %d", i+1)
		if !planChecks[f.Check] {
			return v, fmt.Errorf("%s: check %q is not in the closed list", at, f.Check)
		}
		if strings.TrimSpace(f.Why) == "" {
			return v, fmt.Errorf("%s: why is required", at)
		}
		if f.Check == CheckCoverage {
			if strings.TrimSpace(f.Section) == "" {
				return v, fmt.Errorf("%s: a coverage finding names the uncovered section", at)
			}
		} else if strings.TrimSpace(f.Task) == "" {
			return v, fmt.Errorf("%s: task is required", at)
		}
		if f.Check == CheckQuestion && !open[f.Question] && !settledInPlan(f.Question, in.PlanText) {
			return v, fmt.Errorf("%s: question %q is not an open question of the topic", at, f.Question)
		}
	}
	return v, nil
}

// settledInPlan reports whether q is a non-empty OQ-* question id that appears as a
// whole token in the plan text. Such a question-hold finding reports a question the
// plan still lists under Waits on questions after the topic closed it, so it is
// accepted; an id absent from both the open list and the plan text is still invented.
func settledInPlan(q, planText string) bool {
	if !strings.HasPrefix(q, "OQ-") || len(q) == len("OQ-") {
		return false
	}
	for from := 0; ; {
		i := strings.Index(planText[from:], q)
		if i < 0 {
			return false
		}
		start, end := from+i, from+i+len(q)
		if (start == 0 || !idChar(planText[start-1])) && (end == len(planText) || !idChar(planText[end])) {
			return true
		}
		from = end
	}
}

func idChar(c byte) bool {
	return c == '-' || c == '_' || (c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}

// PlanKey is the wording-independent repeat key of a plan objection: the sorted
// (task, check, section or question) tuples.
func PlanKey(findings []PlanFinding) string {
	tuples := make([]string, 0, len(findings))
	for _, f := range findings {
		tuples = append(tuples, strings.Join([]string{f.Task, f.Check, f.Section + f.Question}, "\x1f"))
	}
	return "plan:" + joinSorted(tuples)
}

// The closed, falsifiable categories of the design fact audit (OQ-RJ4).
const (
	AuditMissingPath    = "missing-path-or-symbol"
	AuditFalsifiedClaim = "falsified-search-claim"
	AuditStaleBuilt     = "stale-built-status"
	AuditLedger         = "unacknowledged-ledger-contradiction"
)

// AuditCategories lists the only categories an audit finding may use.
var AuditCategories = []string{AuditMissingPath, AuditFalsifiedClaim, AuditStaleBuilt, AuditLedger}

// AuditInput is what the loop fills into the design fact-audit brief.
type AuditInput struct {
	DocPath, DocText string
	// Ledgers are the settled ledger paths the document depends on or reads with.
	Ledgers         []string
	VerdictPath     string
	FactCheckReport string
	RulingsRoadmap  string
	ContextDAG      bool
}

const auditInstructions = `You are auditing the facts of a live design document before the owner reads it.
You did not write it. Nothing you do may change this worktree.

Report only falsifiable errors, each in one closed category:
- missing-path-or-symbol: a cited path or symbol does not exist in the tree;
- falsified-search-claim: a negative claim ("x is not in the tree") whose search, re-run, finds x;
- stale-built-status: a Built column or status that the tree contradicts;
- unacknowledged-ledger-contradiction: a new decision row that silently contradicts a settled owner ruling in a ledger the document depends on.

Subjective critique is forbidden: no trade-offs, leanings, scope, structure or wording.
If you cannot name a category and the checked evidence, there is no finding.

Write your verdict to the file named below as one JSON object with this exact schema
(do not add extra keys):
{"outcome": "pass"|"objection",
 "findings": [{"category": "<category>", "path": "<path>", "claim": "<claim>", "checked": "<checked>", "actual": "<actual>"}]}
where "checked" is the command or file you looked at and "actual" what it showed. An
objection carries at least one finding; a pass carries none ("findings": []).`

// AuditBrief builds the live-design fact-and-ledger audit prompt.
func AuditBrief(in AuditInput) string {
	var b strings.Builder
	b.WriteString(auditInstructions)
	fmt.Fprintf(&b, "\n\n## Files\n\n- Document: %s\n- Verdict file: %s\n", in.DocPath, in.VerdictPath)
	b.WriteString("\n## Ledgers\n\n")
	if len(in.Ledgers) == 0 {
		b.WriteString("None.\n")
	}
	for _, l := range in.Ledgers {
		fmt.Fprintf(&b, "- %s\n", l)
	}
	fmt.Fprintf(&b, "\n## Document\n\n```text\n%s\n```\n", strings.TrimRight(in.DocText, "\n"))
	appendContextPreflight(&b, in.FactCheckReport, in.RulingsRoadmap, in.ContextDAG)
	return b.String()
}

// AuditFinding is one finding of a design fact-audit verdict.
type AuditFinding struct {
	Category string `json:"category"`
	Path     string `json:"path"`
	Claim    string `json:"claim"`
	Checked  string `json:"checked"`
	Actual   string `json:"actual"`
}

// AuditVerdict is the decoded design fact-audit verdict.
type AuditVerdict struct {
	Outcome  string         `json:"outcome"`
	Findings []AuditFinding `json:"findings"`
}

// ValidateAudit decodes a fact-audit verdict strictly; a category outside the closed list
// (subjective critique) makes it invalid.
func ValidateAudit(raw []byte) (AuditVerdict, error) {
	var v AuditVerdict
	if err := strictDecode(raw, &v); err != nil {
		return v, err
	}
	if err := checkOutcome(v.Outcome, len(v.Findings)); err != nil {
		return v, err
	}
	for i, f := range v.Findings {
		at := fmt.Sprintf("finding %d", i+1)
		known := false
		for _, c := range AuditCategories {
			known = known || c == f.Category
		}
		if !known {
			return v, fmt.Errorf("%s: category %q is not a falsifiable audit category", at, f.Category)
		}
		for _, s := range []struct{ n, v string }{{"path", f.Path}, {"claim", f.Claim}, {"checked", f.Checked}, {"actual", f.Actual}} {
			if strings.TrimSpace(s.v) == "" {
				return v, fmt.Errorf("%s: %s is empty", at, s.n)
			}
		}
	}
	return v, nil
}

// AuditKey is the wording-independent repeat key of an audit objection: the sorted
// (category, path, checked) tuples.
func AuditKey(findings []AuditFinding) string {
	tuples := make([]string, 0, len(findings))
	for _, f := range findings {
		tuples = append(tuples, strings.Join([]string{f.Category, f.Path, squash(f.Checked)}, "\x1f"))
	}
	return "audit:" + joinSorted(tuples)
}

func checkOutcome(outcome string, findings int) error {
	switch {
	case outcome == OutcomePass && findings > 0:
		return fmt.Errorf("outcome pass carries %d findings", findings)
	case outcome == OutcomeObjection && findings == 0:
		return fmt.Errorf("outcome objection carries no finding")
	case outcome != OutcomePass && outcome != OutcomeObjection:
		return fmt.Errorf("outcome %q is not pass or objection", outcome)
	}
	return nil
}
