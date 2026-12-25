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
