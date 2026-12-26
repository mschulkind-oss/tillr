package main

import (
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/readiness"
)

func TestStatuslineProjectionShowsDisjointCapacityAndQueueBuckets(t *testing.T) {
	pool := readiness.CapacityPool{Workers: 2, Examining: 4, Reserved: 1, Occupied: 7, Limit: 10}
	seq := int64(1)
	p := statuslinePayload{
		RunningLanes: 2, TargetLanes: 10,
		QueueInputSeq:     &seq,
		OrdinaryCapacity:  pool,
		DispositionStatus: "stale",
		Queued:            8,
		QueueBuckets:      map[string]int{"ready": 2, "waiting": 1, "deferred": 0, "needs-owner": 3, "faulted": 2},
	}
	text := formatStatuslineText(p, true, "", false, testingTime())
	for _, want := range []string{"STALE queue cache", "2/10 lanes", "2 workers", "4 gating", "1 reserved", "2 ready", "1 waiting", "3 needs-owner", "2 faulted"} {
		if !strings.Contains(text, want) {
			t.Errorf("statusline %q does not contain %q", text, want)
		}
	}
	if strings.Contains(text, " held)") || strings.Contains(text, " covered:") {
		t.Fatalf("statusline contains a legacy aggregate: %q", text)
	}
}

func testingTime() time.Time { return time.Unix(0, 0).UTC() }
