package telemetrydb

import (
	"slices"
	"testing"
)

// d-ts6Kinds is the exact Tier-2 kind set from the tiered-storage design (D-TS6).
var designTier2Kinds = []string{
	"drain.process-cpu",
	"drain.system-cpu",
	"drain.read-face-timing",
	"drain.lane-cpu",
	"drain.loop-pass",
	"drain.fast-gate-timing",
	"drain.capacity",
	"drain.cgroup-pids",
	"drain.tmp-usage",
	"drain.slot-idle",
	"drain.slot-idle-cleared",
	"drain.store-busy",
}

func TestTier2KindsMatchD_TS6Exactly(t *testing.T) {
	want := append([]string(nil), designTier2Kinds...)
	slices.Sort(want)
	got := Tier2Kinds()
	if !slices.Equal(got, want) {
		t.Fatalf("Tier2Kinds() = %v, want exactly %v", got, want)
	}
	for _, kind := range designTier2Kinds {
		if !IsTier2Kind(kind) {
			t.Fatalf("IsTier2Kind(%q) = false, want true", kind)
		}
	}
}

func TestTier1KindsAreNotTier2(t *testing.T) {
	for _, kind := range []string{
		"drain.backend-probe",
		"drain.ci-probe-ok",
		"drain.ci-probe-error",
		"drain.live-env-ok",
		"drain.live-env-error",
		"drain.heavy-progress",
		"drain.heartbeat",
		"",
	} {
		if IsTier2Kind(kind) {
			t.Fatalf("IsTier2Kind(%q) = true, want false (Tier-1 or unknown)", kind)
		}
	}
}
