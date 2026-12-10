package postgatereview

import (
	"fmt"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/reviewcheck"
)

// Reader is one triggered read-only reader: its seat, its brief, and the strict
// validator of its verdict. Name is unique within one run.
type Reader struct {
	Name     string
	Seat     string // reviewcheck.ReaderCompliance or reviewcheck.ReaderReview
	Brief    string
	Validate func(raw []byte) (Verdict, error)
}

// Verdict is one validated reader verdict reduced to what routing needs. Key is the
// wording-independent repeat key of an objection and is empty on a pass.
type Verdict struct {
	Reader     string
	Seat       string
	Pass       bool
	Key        string
	Objections []reviewcheck.Objection
}

// ComplianceReader is the one multi-policy compliance run over every matched rulebook.
// Each objection is repaired by the repair actor its policy names.
func ComplianceReader(in reviewcheck.ComplianceInput) Reader {
	actors := map[string]string{}
	for _, m := range in.Policies {
		actors[m.Rulebook.ID] = m.Rulebook.RepairActor
	}
	return Reader{
		Name: "compliance", Seat: reviewcheck.ReaderCompliance, Brief: reviewcheck.ComplianceBrief(in),
		Validate: func(raw []byte) (Verdict, error) {
			v, err := reviewcheck.ValidateCompliance(raw, in)
			if err != nil {
				return Verdict{}, err
			}
			out := Verdict{Reader: "compliance", Seat: reviewcheck.ReaderCompliance, Pass: v.Outcome == reviewcheck.OutcomePass}
			if out.Pass {
				return out, nil
			}
			out.Key = reviewcheck.ComplianceKey(v.Findings)
			for _, f := range v.Findings {
				out.Objections = append(out.Objections, reviewcheck.Objection{
					Reader:    reviewcheck.ReaderCompliance,
					Actor:     actor(actors[f.Policy]),
					File:      f.File,
					Text:      fmt.Sprintf("%s / %s at %s: %s (rule: %q; line: %q)", f.Policy, f.Heading, f.Place, f.Why, f.RuleQuote, f.LineQuote),
					Policy:    f.Policy,
					Heading:   f.Heading,
					Place:     f.Place,
					ProseOnly: reviewcheck.IsProseOnlyCompliance(f.Policy, f.Heading),
				})
			}
			return out, nil
		},
	}
}

// LandingReader is the in-scope landing review of the whole candidate at final merge.
// A cannot-judge verdict is not a usable verdict and counts as malformed.
func LandingReader(in reviewcheck.LandingInput) Reader {
	return Reader{
		Name: "landing", Seat: reviewcheck.ReaderReview, Brief: reviewcheck.LandingBrief(in),
		Validate: func(raw []byte) (Verdict, error) {
			v, _, err := reviewcheck.ValidateLanding(raw, in)
			if err != nil {
				return Verdict{}, err
			}
			if v.Outcome != reviewcheck.OutcomePass && v.Outcome != reviewcheck.OutcomeObjection {
				return Verdict{}, fmt.Errorf("landing review could not judge the candidate")
			}
			out := Verdict{Reader: "landing", Seat: reviewcheck.ReaderReview, Pass: v.Outcome == reviewcheck.OutcomePass}
			if out.Pass {
				return out, nil
			}
			out.Key = reviewcheck.LandingKey(v)
			for _, id := range reviewcheck.UnmetCriteria(v) {
				out.Objections = append(out.Objections, reviewcheck.Objection{
					Reader: reviewcheck.ReaderReview, Actor: reviewcheck.ActorWorker, Text: "criterion " + id + " is not met",
				})
			}
			for _, f := range v.Findings {
				out.Objections = append(out.Objections, reviewcheck.Objection{
					Reader: reviewcheck.ReaderReview, Actor: reviewcheck.ActorWorker, File: f.Path,
					Text: fmt.Sprintf("%s (line %d): %s — %s", f.Category, f.Line, f.What, f.Why),
				})
			}
			return out, nil
		},
	}
}

// PlanReader is the companion-plan readiness review of one plan; the designer repairs it.
func PlanReader(in reviewcheck.PlanInput) Reader {
	name := "plan:" + in.PlanPath
	return Reader{
		Name: name, Seat: reviewcheck.ReaderReview, Brief: reviewcheck.PlanBrief(in),
		Validate: func(raw []byte) (Verdict, error) {
			v, err := reviewcheck.ValidatePlan(raw, in)
			if err != nil {
				return Verdict{}, err
			}
			out := Verdict{Reader: name, Seat: reviewcheck.ReaderReview, Pass: v.Outcome == reviewcheck.OutcomePass}
			if out.Pass {
				return out, nil
			}
			out.Key = reviewcheck.PlanKey(v.Findings)
			for _, f := range v.Findings {
				where := strings.TrimSpace(f.Section + " " + f.Question)
				out.Objections = append(out.Objections, reviewcheck.Objection{
					Reader: reviewcheck.ReaderReview, Actor: reviewcheck.ActorDesigner, File: in.PlanPath,
					Text: fmt.Sprintf("task %s, %s %s: %s", f.Task, f.Check, where, f.Why),
				})
			}
			return out, nil
		},
	}
}

// AuditReader is the fact-and-ledger audit of one live design; the designer repairs it.
func AuditReader(in reviewcheck.AuditInput) Reader {
	name := "audit:" + in.DocPath
	return Reader{
		Name: name, Seat: reviewcheck.ReaderReview, Brief: reviewcheck.AuditBrief(in),
		Validate: func(raw []byte) (Verdict, error) {
			v, err := reviewcheck.ValidateAudit(raw)
			if err != nil {
				return Verdict{}, err
			}
			out := Verdict{Reader: name, Seat: reviewcheck.ReaderReview, Pass: v.Outcome == reviewcheck.OutcomePass}
			if out.Pass {
				return out, nil
			}
			out.Key = reviewcheck.AuditKey(v.Findings)
			for _, f := range v.Findings {
				out.Objections = append(out.Objections, reviewcheck.Objection{
					Reader: reviewcheck.ReaderReview, Actor: reviewcheck.ActorDesigner, File: f.Path,
					Text: fmt.Sprintf("%s: %s — checked %s, found %s", f.Category, f.Claim, f.Checked, f.Actual),
				})
			}
			return out, nil
		},
	}
}

func actor(a string) string {
	if a == "" {
		return reviewcheck.ActorWorker
	}
	return a
}
