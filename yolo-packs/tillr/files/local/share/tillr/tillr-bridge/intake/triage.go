package intake

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

const (
	TriageRouteDuplicate     = "duplicate"
	TriageRouteCanonicalBug  = "canonical_bug"
	TriageRouteInvestigation = "investigation"
	TriageRouteOwnerJudgment = "owner_judgment"
	TriageRouteNeedsInfo     = "needs_info"
	TriageRouteClosed        = "closed"
)

var triageRoutes = map[string]bool{
	TriageRouteDuplicate: true, TriageRouteCanonicalBug: true,
	TriageRouteInvestigation: true, TriageRouteOwnerJudgment: true,
	TriageRouteNeedsInfo: true, TriageRouteClosed: true,
}

// TriageEvidence contains only structured facts established by triage. Titles and
// incidental words are deliberately absent: duplicate decisions never use lexical score.
type TriageEvidence struct {
	Component    string   `json:"component"`
	Symptoms     []string `json:"symptoms"`
	Reproduction string   `json:"reproduction"`
}

// TriageCandidate is a read-only projection of current work considered by the triage seat.
type TriageCandidate struct {
	Reference    string   `json:"reference"`
	Title        string   `json:"title,omitempty"`
	Body         string   `json:"body,omitempty"`
	ItemKind     string   `json:"item_kind,omitempty"`
	State        string   `json:"state,omitempty"`
	SourceRefs   []string `json:"source_refs,omitempty"`
	ExternalRefs []string `json:"external_refs,omitempty"`
	TriageEvidence
}

// TriagePlan is the local effect selected by a valid terminal triage route.
type TriagePlan struct {
	Door           string
	ExternalStatus string
	CreatesItem    bool
}

// ValidateTriageDecision enforces the shape of the six terminal routes before any write.
func ValidateTriageDecision(dec TriageDecision) error {
	route := strings.TrimSpace(dec.Route)
	if route == "" {
		return fmt.Errorf("triage-route-required")
	}
	if !triageRoutes[route] {
		return fmt.Errorf("triage-route-unsupported: %s", route)
	}
	if dec.RouteVersion < 1 {
		return fmt.Errorf("route-version-required")
	}
	switch dec.Kind {
	case "bug", "feature", "question", "unclassified":
	default:
		return fmt.Errorf("triage-kind-required")
	}
	if strings.TrimSpace(dec.NextActor) == "" {
		return fmt.Errorf("next-actor-required: %s", route)
	}
	if strings.TrimSpace(dec.Reason) == "" {
		return fmt.Errorf("reason-required: %s", route)
	}
	if route == TriageRouteCanonicalBug {
		if strings.TrimSpace(dec.CanonicalRef) == "" {
			return fmt.Errorf("canonical-ref-required")
		}
		if len(dec.Criteria) == 0 {
			return fmt.Errorf("checkable-criteria-required")
		}
		for _, criterion := range dec.Criteria {
			if strings.TrimSpace(criterion) == "" {
				return fmt.Errorf("checkable-criteria-required")
			}
		}
	}
	if route == TriageRouteDuplicate {
		if strings.TrimSpace(dec.CanonicalRef) == "" {
			return fmt.Errorf("canonical-ref-required")
		}
		if len(dec.DuplicateRefs) == 0 {
			return fmt.Errorf("duplicate-ref-required")
		}
	}
	if route == TriageRouteNeedsInfo && strings.TrimSpace(dec.Question) == "" {
		return fmt.Errorf("question-required")
	}
	return nil
}

// PlanTriage maps a validated decision to one concrete local effect.
func PlanTriage(dec TriageDecision) (TriagePlan, error) {
	if err := ValidateTriageDecision(dec); err != nil {
		return TriagePlan{}, err
	}
	switch dec.Route {
	case TriageRouteCanonicalBug:
		return TriagePlan{Door: DoorRequest, ExternalStatus: "triaged", CreatesItem: true}, nil
	case TriageRouteInvestigation, TriageRouteOwnerJudgment:
		return TriagePlan{Door: DoorIdea, ExternalStatus: "triaged", CreatesItem: true}, nil
	case TriageRouteDuplicate, TriageRouteClosed:
		return TriagePlan{ExternalStatus: "wontfix"}, nil
	case TriageRouteNeedsInfo:
		return TriagePlan{ExternalStatus: "needs_info"}, nil
	default:
		panic("validated triage route is not planned")
	}
}

// FindSemanticDuplicate compares established symptoms and affected component. It
// intentionally ignores title similarity and accepts differently worded reports only
// after their semantic evidence has been normalized by the triage seat.
func FindSemanticDuplicate(current TriageEvidence, candidates []TriageCandidate) (string, bool) {
	component := normalizeEvidence(current.Component)
	if component == "" || len(current.Symptoms) == 0 {
		return "", false
	}
	want := normalizeEvidenceSet(current.Symptoms)
	for _, candidate := range candidates {
		if normalizeEvidence(candidate.Component) != component {
			continue
		}
		if normalizedSetsEqual(want, normalizeEvidenceSet(candidate.Symptoms)) {
			return candidate.Reference, true
		}
	}
	return "", false
}

func normalizeEvidence(s string) string {
	fields := strings.Fields(strings.ToLower(strings.TrimSpace(s)))
	return strings.Join(fields, " ")
}

func normalizeEvidenceSet(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]bool)
	for _, value := range in {
		value = normalizeEvidence(value)
		if value != "" && !seen[value] {
			seen[value] = true
			out = append(out, value)
		}
	}
	sort.Strings(out)
	return out
}

func normalizedSetsEqual(a, b []string) bool {
	if len(a) == 0 || len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func encodeTriagePointers(dec TriageDecision) (string, string) {
	duplicates, _ := json.Marshal(dec.DuplicateRefs)
	canonical := dec.CanonicalRef
	if canonical == "" {
		canonical = ""
	}
	return canonical, string(duplicates)
}
