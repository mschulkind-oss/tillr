package reviewcheck

import (
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/diffreview"
)

const criterionNotMetRaw = `{"outcome":"objection","criteria":[{"id":"c1","status":"not-met"}],
"findings":[{"category":"criterion-not-met","path":"main.go","line":1,"what":"c1 is not met","why":"no option in the tree"}],
"paths":[{"path":"config/x.toml","read":true},{"path":"main.go","read":true}]}`

func TestLandingCriterionNotMetCategoryAccepted(t *testing.T) {
	t.Parallel()
	crit := diffreview.Criterion{ID: "c1", Text: "Adds the option."}
	v, dropped, err := ValidateLanding([]byte(criterionNotMetRaw), landingIn(false, crit))
	if err != nil {
		t.Fatalf("criterion-not-met finding rejected: %v", err)
	}
	if len(dropped) != 0 || len(v.Findings) != 1 || v.Outcome != OutcomeObjection {
		t.Fatalf("criterion-not-met finding not kept as objection: %+v dropped=%v", v, dropped)
	}
}

func TestLandingCriterionNotMetInBrief(t *testing.T) {
	t.Parallel()
	crit := diffreview.Criterion{ID: "c1", Text: "Adds the option."}
	if b := LandingBrief(landingIn(false, crit)); !strings.Contains(b, "criterion-not-met") {
		t.Error("landing brief does not list criterion-not-met among allowed categories")
	}
}

func TestLandingCriterionCategoryAccepted(t *testing.T) {
	t.Parallel()
	crit := diffreview.Criterion{ID: "c1", Text: "Adds the option."}
	raw := strings.Replace(criterionNotMetRaw, `"category":"criterion-not-met"`, `"category":"criterion"`, 1)
	v, _, err := ValidateLanding([]byte(raw), landingIn(false, crit))
	if err != nil {
		t.Fatalf("criterion finding rejected: %v", err)
	}
	if len(v.Findings) != 1 || v.Findings[0].Category != "criterion" {
		t.Fatalf("criterion finding not kept: %+v", v.Findings)
	}
}

func TestLandingBogusCategoryRejected(t *testing.T) {
	t.Parallel()
	crit := diffreview.Criterion{ID: "c1", Text: "Adds the option."}
	for _, bogus := range []string{"criterion-met", "criterion_not_met", "criterion-not-met-ish", "taste"} {
		raw := strings.Replace(criterionNotMetRaw, `"category":"criterion-not-met"`, `"category":"`+bogus+`"`, 1)
		if _, _, err := ValidateLanding([]byte(raw), landingIn(false, crit)); err == nil {
			t.Errorf("bogus category %q accepted", bogus)
		}
	}
}
