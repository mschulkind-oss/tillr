package dst

import (
	"fmt"
	"slices"
	"strings"
)

// SemanticInput names the durable work attempted, rather than the execution
// identity carrying it. Event and run IDs are deliberately absent: restarting
// a loop must not replenish an attempt budget for unchanged work.
type SemanticInput struct {
	Kind            string
	CandidateSHA    string
	BaseSHA         string
	ConflictLineage string
	SourceHead      string
	TargetHead      string
}

const (
	SemanticGate  = "gate"
	SemanticStage = "stage"
)

func GateInput(candidateSHA, baseSHA string) SemanticInput {
	return SemanticInput{Kind: SemanticGate, CandidateSHA: candidateSHA, BaseSHA: baseSHA}
}

func StageInput(conflictLineage, sourceHead, targetHead string) SemanticInput {
	return SemanticInput{Kind: SemanticStage, ConflictLineage: conflictLineage, SourceHead: sourceHead, TargetHead: targetHead}
}

func (in SemanticInput) valid() bool {
	switch in.Kind {
	case SemanticGate:
		return in.CandidateSHA != "" && in.BaseSHA != "" && in.ConflictLineage == "" && in.SourceHead == "" && in.TargetHead == ""
	case SemanticStage:
		return in.ConflictLineage != "" && in.SourceHead != "" && in.TargetHead != "" && in.CandidateSHA == "" && in.BaseSHA == ""
	default:
		return false
	}
}

func (in SemanticInput) key() string {
	if in.Kind == SemanticGate {
		return strings.Join([]string{in.Kind, in.CandidateSHA, in.BaseSHA}, "\x00")
	}
	return strings.Join([]string{in.Kind, in.ConflictLineage, in.SourceHead, in.TargetHead}, "\x00")
}

// SemanticBudgetStep is one durable DST observation. Evidence is the complete
// refusal evidence retained at that point; Superseded marks this semantic input
// as no longer dispatchable. Attempt and Dispatch are separate so an oracle can
// catch both retry loops and stale dispatches after preservation.
type SemanticBudgetStep struct {
	Input      SemanticInput
	Attempt    bool
	Evidence   []string
	Superseded bool
	Dispatch   bool
}

// SemanticBudget checks monotonic progress independently of loop/run/event IDs.
// A SemanticBudget is intentionally retained across a simulated restart.
type SemanticBudget struct {
	limit      int
	attempts   map[string]int
	evidence   []string
	superseded map[string]bool
}

func NewSemanticBudget(limit int) *SemanticBudget {
	if limit < 1 {
		limit = 1
	}
	return &SemanticBudget{limit: limit, attempts: make(map[string]int), superseded: make(map[string]bool)}
}

// Check updates the oracle with one observation and returns a safety finding on
// the first violated invariant. A nil finding is a passing observation.
func (b *SemanticBudget) Check(step SemanticBudgetStep) *Finding {
	if b == nil {
		return semanticBudgetFinding("nil semantic budget")
	}
	if !step.Input.valid() {
		return semanticBudgetFinding(fmt.Sprintf("invalid semantic input %+v", step.Input))
	}
	key := step.Input.key()
	for _, retained := range b.evidence {
		if !slices.Contains(step.Evidence, retained) {
			return semanticBudgetFinding("dropped refusal evidence: " + retained)
		}
	}
	for _, evidence := range step.Evidence {
		if evidence == "" {
			return semanticBudgetFinding("empty refusal evidence")
		}
		if !slices.Contains(b.evidence, evidence) {
			b.evidence = append(b.evidence, evidence)
		}
	}
	if step.Superseded {
		b.superseded[key] = true
	}
	if step.Dispatch && b.superseded[key] {
		return semanticBudgetFinding(fmt.Sprintf("superseded semantic input became dispatchable again: %+v", step.Input))
	}
	if step.Attempt {
		b.attempts[key]++
		if b.attempts[key] > b.limit {
			return semanticBudgetFinding(fmt.Sprintf("attempt budget replenished for unchanged semantic input %+v (%d > %d)", step.Input, b.attempts[key], b.limit))
		}
	}
	return nil
}

func semanticBudgetFinding(reason string) *Finding {
	return &Finding{Code: "semantic-budget", Outcome: "safety", Reason: reason}
}
