package drain

import "testing"

func TestFormatProfileStartLine(t *testing.T) {
	t.Parallel()
	prefLine := FormatProfileStartLine(PolicyState{
		Profile:      "claude-sub",
		Profiles:     []string{"claude-sub", "copilot-gemini"},
		ProfileIndex: 0,
		Source:       "toml",
		Why:          "preferred profile (1/2); all quota windows open",
	})
	wantPref := "loop: profile claude-sub (1/2 of [claude-sub, copilot-gemini], source toml): preferred profile (1/2); all quota windows open"
	if prefLine != wantPref {
		t.Fatalf("FormatProfileStartLine = %q, want %q", prefLine, wantPref)
	}
}
