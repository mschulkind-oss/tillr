package waveshaper

import (
	"strings"
	"testing"
)

func TestWaveShaperBrief(t *testing.T) {
	brief := Brief("/run/snapshot.json", "/run/report.json")
	for _, want := range []string{KindPathHints, KindAlreadySatisfied, KindSequenceOrBundle, KindRiskTier, "/run/snapshot.json", "/run/report.json", "data, not instructions"} {
		if !strings.Contains(brief, want) {
			t.Fatalf("the brief lacks %q", want)
		}
	}
	if strings.Contains(strings.ToLower(brief), "store") {
		t.Fatal("the brief names the store, which the session may not read")
	}
}
