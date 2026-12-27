package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/whyview"
	"github.com/mschulkind-oss/tillr-drain/readiness"
)

func TestWhyCachedSummaryReservedWarmIsNotActive(t *testing.T) {
	ordinary := readiness.CapacityPool{Workers: 1, Reserved: 2, Limit: 4}
	ordinary = readiness.ProjectCapacity(ordinary.Workers, ordinary.Examining, ordinary.Reserved, ordinary.Limit)
	var buf bytes.Buffer
	printWhyCachedSummary(&buf, whyview.WhyCachedSummary{Capacity: whyview.WhyCapacity{Ordinary: ordinary, Express: readiness.ProjectCapacity(0, 0, 0, 2)}})
	got := buf.String()
	want := "ordinary 1/4 active (1 workers, 0 gating), 3 free, 2 warm reserved"
	if !strings.Contains(got, want) || strings.Contains(got, "occupied") {
		t.Fatalf("reserved leases must read as warm capacity, not active occupancy; got %q", got)
	}
}

func TestWhyCachedSummaryMaintenanceSplit(t *testing.T) {
	var buf bytes.Buffer
	age := int64(7200000)
	printWhyCachedSummary(&buf, whyview.WhyCachedSummary{Maintenance: whyview.WhyMaintenanceSummary{MilestoneCount: 3, MaintenanceCount: 2, OldestAgeMS: &age}})
	if got := buf.String(); !strings.Contains(got, "queue groups: milestone 3 | maintenance 2 (heavy-repair/slow-check/defect), oldest 2h0m0s") {
		t.Fatalf("maintenance split missing: %q", got)
	}
}

func TestWhyCachedSummaryDominantFaultSnippet(t *testing.T) {
	var buf bytes.Buffer
	printWhyCachedSummary(&buf, whyview.WhyCachedSummary{DominantFault: &whyview.WhyFaultCause{Reason: "stale-base", Count: 8, Detail: "stale item_base_sha abc"}})
	if got := buf.String(); !strings.Contains(got, "faulted: 8 stale-base | stale item_base_sha abc") {
		t.Fatalf("dominant fault snippet missing: %q", got)
	}
}

func TestWhyCachedSummaryHighLeaseEpochWarning(t *testing.T) {
	var buf bytes.Buffer
	printWhyCachedSummary(&buf, whyview.WhyCachedSummary{HighLeaseEpoch: whyview.WhyHighLeaseEpoch{Lanes: 2, MaxEpoch: 25846}})
	if got := buf.String(); !strings.Contains(got, "warning: 2 lane(s) with high cumulative lease epoch (lease_epoch >= 100, max 25846)") {
		t.Fatalf("high lease epoch warning missing: %q", got)
	}
	buf.Reset()
	printWhyCachedSummary(&buf, whyview.WhyCachedSummary{})
	if strings.Contains(buf.String(), "high cumulative lease epoch") {
		t.Fatalf("no high lease epochs must print no warning: %q", buf.String())
	}
}
