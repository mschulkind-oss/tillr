package run

import "testing"

func TestDecodeMechanicVerdictRejectsInvalidSummary(t *testing.T) {
	for _, summary := range []string{
		"OBSTACLE: access\nRESULT: blocked",
		`{"verdict":"retry_with_brief"}`,
		`{"verdict":"retrywithbrief","diagnosis":"Retry later."}`,
		`{"verdict":"done","diagnosis":"Retry later."}`,
	} {
		if _, err := DecodeMechanicVerdict(summary); err == nil {
			t.Errorf("accepted invalid mechanic summary %q", summary)
		}
	}
}

func TestDecodeMechanicVerdictFindings(t *testing.T) {
	for _, tt := range []struct {
		payload string
		valid   bool
	}{
		{`[{"criterion":"c5","problem":"still fails","paths":["src/code.go"]}]`, true},
		{`[{"check":"gate-name","problem":"still fails","paths":["src/code.go"]}]`, true},
		{`[{"criterion":"c5","check":"gate-name","problem":"still fails","paths":["src/code.go"]}]`, false},
		{`[{"check":"gate-name","problem":"still fails","paths":["src/../code.go"]}]`, false},
		{`[{"check":"gate-name","problem":"still fails","paths":["/abs.go"]}]`, false},
		{`[{"check":"gate-name","problem":"still fails","paths":17}]`, false},
		{`null`, false},
	} {
		v, err := DecodeMechanicVerdict(`{"verdict":"retry_with_brief","diagnosis":"needs work","findings":` + tt.payload + `}`)
		if err != nil {
			t.Fatalf("decode %s: %v", tt.payload, err)
		}
		if valid := len(v.Findings) == 1 && v.Findings[0].Valid(); valid != tt.valid {
			t.Errorf("findings %s: valid=%v, want %v", tt.payload, valid, tt.valid)
		}
	}
}
