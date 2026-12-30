package drain

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/aimd"
	"github.com/mschulkind-oss/tillr/statepartition"
)

func TestReportRefSweepFailureIgnoresContextCanceled(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	l := &Loop{cfg: LoopConfig{Report: &buf}}
	l.reportRefSweepFailure(context.Canceled)
	if buf.Len() != 0 {
		t.Fatalf("expected no log on context.Canceled, got %q", buf.String())
	}
	l.reportRefSweepFailure(context.DeadlineExceeded)
	if !strings.Contains(buf.String(), "ref sweep failed") {
		t.Fatalf("expected log on DeadlineExceeded, got %q", buf.String())
	}
}

func TestFormatStartupFaultsIncludesIDsAndReasons(t *testing.T) {
	t.Parallel()
	got := formatStartupFaults([]statepartition.Fault{
		{Kind: "orphan-lease", ItemID: "item-a", Reason: "lease without owner"},
		{Kind: "global-mismatch", Reason: "trunk diverged"},
	})
	for _, want := range []string{"orphan-lease[item-a]: lease without owner", "global-mismatch: trunk diverged"} {
		if !strings.Contains(got, want) {
			t.Fatalf("formatStartupFaults = %q, missing %q", got, want)
		}
	}
}

func TestAIMDSuppressesNoOpHeadroomHoldTransitionLog(t *testing.T) {
	t.Parallel()
	var logBuf bytes.Buffer
	psi := aimd.PSIReadings{Available: true, CPUAvg60: 20.0, MemAvg60: 6.0, IOAvg60: 0.0}
	l := &Loop{
		cfg: LoopConfig{
			Lanes:  []string{"lane-1", "lane-2", "lane-3", "lane-4"},
			Report: &logBuf,
		},
	}
	l.scale.aimdReadPSI = func() aimd.PSIReadings { return psi }
	base := time.Date(2026, 12, 30, 1, 0, 0, 0, time.UTC)
	l.evaluateAIMD(nil, base)
	// mem_psi=6% triggers hold (4 -> 4) without changing lane count or entering congested.
	l.evaluateAIMD(nil, base.Add(aimdSampleInterval))
	if strings.Contains(logBuf.String(), "ordinary lanes 4 -> 4") {
		t.Fatalf("unexpected no-op AIMD log: %q", logBuf.String())
	}
}
