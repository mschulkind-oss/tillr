package mechanic

import "testing"

func TestPoolClaimReleaseAndSummary(t *testing.T) {
	t.Parallel()
	var p Pool
	if !p.Claim("run-1", "item-1", 1) {
		t.Fatal("first claim should succeed")
	}
	if !p.Claim("run-1", "item-1", 1) {
		t.Fatal("re-claiming same runKey should be idempotent")
	}
	if p.Claim("run-2", "item-2", 1) {
		t.Fatal("second claim should fail when max_concurrent=1")
	}
	if got := p.ActiveCount(); got != 1 {
		t.Fatalf("ActiveCount = %d, want 1", got)
	}
	if got := p.Summary(); got != "run-1" {
		t.Fatalf("Summary = %q, want run-1", got)
	}
	p.Release("run-1")
	if !p.Claim("run-2", "item-2", 1) {
		t.Fatal("claim after release should succeed")
	}
	if got := p.ActiveRuns(); len(got) != 1 || got["run-2"] != "item-2" {
		t.Fatalf("ActiveRuns = %v, want map[run-2:item-2]", got)
	}
}
