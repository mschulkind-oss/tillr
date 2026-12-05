package heavyproof

import (
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/gatespans"
)

func TestHeavyStatusLineShowsGreenCommitAndProofAge(t *testing.T) {
	t.Parallel()
	status := gatespans.HeavyStatus{GreenCommit: "abcdef1234567890", GreenProvedAt: time.Now().Add(-2 * time.Hour)}
	line := HeavyStatusLine(status)
	if !strings.Contains(line, "green="+boundary.ShortSHA(status.GreenCommit)) || !strings.Contains(line, "proved_age=2h0m0s") {
		t.Fatal(line)
	}
	status.GreenProvedAt = time.Time{}
	if line := HeavyStatusLine(status); !strings.Contains(line, "proved_age=unknown") || !strings.Contains(line, "disabled=0") {
		t.Fatal(line)
	}
	status.DisabledCount = 3
	if line := HeavyStatusLine(status); !strings.Contains(line, "disabled=3") {
		t.Fatal(line)
	}
}
