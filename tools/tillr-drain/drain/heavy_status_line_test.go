package drain

import (
	"strings"
	"testing"
	"time"
)

func TestHeavyStatusLineShowsGreenCommitAndProofAge(t *testing.T) {
	t.Parallel()
	status := HeavyStatus{GreenCommit: "abcdef1234567890", GreenProvedAt: time.Now().Add(-2 * time.Hour)}
	line := heavyStatusLine(status)
	if !strings.Contains(line, "green="+shortSHA(status.GreenCommit)) || !strings.Contains(line, "proved_age=2h0m0s") {
		t.Fatal(line)
	}
	status.GreenProvedAt = time.Time{}
	if line := heavyStatusLine(status); !strings.Contains(line, "proved_age=unknown") || !strings.Contains(line, "disabled=0") {
		t.Fatal(line)
	}
	status.DisabledCount = 3
	if line := heavyStatusLine(status); !strings.Contains(line, "disabled=3") {
		t.Fatal(line)
	}
}
