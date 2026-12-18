package quota

import (
	"testing"
	"time"
)

func TestProbeIntervalDefaultIsThreeMinutes(t *testing.T) {
	t.Parallel()
	if ProbeInterval != 3*time.Minute {
		t.Fatalf("ProbeInterval = %v, want 3m", ProbeInterval)
	}
}
