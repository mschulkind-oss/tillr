package heavy

import "testing"

func TestHeavyRunReuseCounts(t *testing.T) {
	run := HeavyRun{
		ReusedChecks: []string{"a", "b"},
		Checks:       []HeavyCheck{{CheckID: "a"}, {CheckID: "c"}, {CheckID: "d"}},
	}
	reused, executed := run.ReuseCounts()
	if reused != 2 || executed != 2 {
		t.Fatalf("reused/executed = %d/%d, want 2/2", reused, executed)
	}
}
