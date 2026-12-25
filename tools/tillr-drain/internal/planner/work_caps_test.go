package planner

import (
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
)

// workRun is an active run that counts under the given work keys.
func workRun(id, itemID string, keys ...string) ActiveRun {
	return ActiveRun{RunID: id, ItemID: itemID, WorkKeys: keys}
}

// A zero work cap holds every new claim on its key, and a positive cap holds the claim once
// its count is full. Each of the three kinds is covered: a workflow reference, fixer and mechanic.
func TestWorkCapHoldForZeroAndPositiveByKind(t *testing.T) {
	t.Parallel()

	const workflow = "scouted-design@v1"
	tests := []struct {
		name   string
		limits map[string]int
		runs   map[string]ActiveRun
		claim  WorkClaim
		want   string // empty means the claim is open
		runsIn string
	}{
		{"workflow zero holds", map[string]int{workflow: 0}, nil,
			WorkClaim{ItemID: "item-new", Keys: []string{workflow}}, "work cap scouted-design@v1 (0/0)", ""},
		{"workflow positive holds when full", map[string]int{workflow: 1},
			map[string]ActiveRun{"run-a": workRun("run-a", "item-a", workflow)},
			WorkClaim{ItemID: "item-new", Keys: []string{workflow}}, "work cap scouted-design@v1 (1/1)", "run-a"},
		{"workflow positive admits under cap", map[string]int{workflow: 2},
			map[string]ActiveRun{"run-a": workRun("run-a", "item-a", workflow)},
			WorkClaim{ItemID: "item-new", Keys: []string{workflow}}, "", ""},
		{"fixer zero holds", map[string]int{WorkKeyFixer: 0}, nil,
			WorkClaim{ItemID: "fixer-new", Keys: []string{WorkKeyFixer}}, "work cap fixer (0/0)", ""},
		{"fixer positive holds when full", map[string]int{WorkKeyFixer: 1},
			map[string]ActiveRun{"run-f": workRun("run-f", "fixer-a", WorkKeyFixer)},
			WorkClaim{ItemID: "fixer-new", Keys: []string{WorkKeyFixer}}, "work cap fixer (1/1)", "run-f"},
		{"fixer positive admits under cap", map[string]int{WorkKeyFixer: 2},
			map[string]ActiveRun{"run-f": workRun("run-f", "fixer-a", WorkKeyFixer)},
			WorkClaim{ItemID: "fixer-new", Keys: []string{WorkKeyFixer}}, "", ""},
		{"mechanic zero holds", map[string]int{WorkKeyMechanic: 0}, nil,
			WorkClaim{ItemID: "alert-m", Keys: []string{WorkKeyMechanic}}, "work cap mechanic (0/0)", ""},
		{"mechanic positive holds when full", map[string]int{WorkKeyMechanic: 1},
			map[string]ActiveRun{"run-m": workRun("run-m", "alert-x", WorkKeyMechanic)},
			WorkClaim{ItemID: "alert-m", Keys: []string{WorkKeyMechanic}}, "work cap mechanic (1/1)", "run-m"},
		{"mechanic positive admits under cap", map[string]int{WorkKeyMechanic: 2},
			map[string]ActiveRun{"run-m": workRun("run-m", "alert-x", WorkKeyMechanic)},
			WorkClaim{ItemID: "alert-m", Keys: []string{WorkKeyMechanic}}, "", ""},
		{"key without a cap never holds", map[string]int{workflow: 0},
			map[string]ActiveRun{"run-f": workRun("run-f", "fixer-a", WorkKeyFixer)},
			WorkClaim{ItemID: "fixer-new", Keys: []string{WorkKeyFixer}}, "", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			hold := WorkCapHoldFor(tc.limits, tc.runs, tc.claim)
			if hold.Text != tc.want {
				t.Fatalf("hold = %q, want %q", hold.Text, tc.want)
			}
			if tc.want == "" {
				if hold.Reason != "" {
					t.Fatalf("open claim has reason %q", hold.Reason)
				}
				return
			}
			if hold.Reason != drainmodel.ReasonWorkCapped {
				t.Fatalf("reason = %q, want %q", hold.Reason, drainmodel.ReasonWorkCapped)
			}
			if hold.Runs != tc.runsIn {
				t.Fatalf("holding runs = %q, want %q", hold.Runs, tc.runsIn)
			}
		})
	}
}

// An item already counted under a full workflow cap continues to its next run, and its parallel
// runs count once: two runs of one item fill one slot, not two.
func TestWorkCapCountsItemOnceAndLetsItContinue(t *testing.T) {
	t.Parallel()

	const workflow = "scouted-design@v1"
	limits := map[string]int{workflow: 1}
	counted := map[string]ActiveRun{"run-a1": workRun("run-a1", "item-a", workflow)}
	if hold := WorkCapHoldFor(limits, counted, WorkClaim{ItemID: "item-a", Keys: []string{workflow}}); hold.Reason != "" {
		t.Fatalf("counted item's next run held at full cap: %q", hold.Text)
	}
	if hold := WorkCapHoldFor(limits, counted, WorkClaim{ItemID: "item-b", Keys: []string{workflow}}); hold.Text != "work cap scouted-design@v1 (1/1)" {
		t.Fatalf("other item at full cap = %q, want (1/1)", hold.Text)
	}

	// Two parallel runs of item-a count as one item, so a cap of two still admits item-b.
	parallel := map[string]ActiveRun{
		"run-a1": workRun("run-a1", "item-a", workflow),
		"run-a2": workRun("run-a2", "item-a", workflow),
	}
	if hold := WorkCapHoldFor(map[string]int{workflow: 2}, parallel, WorkClaim{ItemID: "item-b", Keys: []string{workflow}}); hold.Reason != "" {
		t.Fatalf("parallel runs of one item counted twice: held %q", hold.Text)
	}
	if hold := WorkCapHoldFor(map[string]int{workflow: 1}, parallel, WorkClaim{ItemID: "item-b", Keys: []string{workflow}}); hold.Text != "work cap scouted-design@v1 (1/1)" {
		t.Fatalf("parallel runs at cap 1 = %q, want (1/1)", hold.Text)
	}
}

// The preview check holds a claim under a zero work cap, names the cap, the count and the holding
// runs, and leaves an already-active run alone under a lowered cap.
func TestCapCheckOpenHoldsWorkCapAtPreview(t *testing.T) {
	t.Parallel()

	p := &planner{
		workCaps:        map[string]int{WorkKeyFixer: 0, "scouted-design@v1": 1},
		activeByBackend: map[string]int{},
		activeBySeat:    map[string]int{},
		activeRuns: map[string]ActiveRun{
			"run-s1": workRun("run-s1", "item-s1", "scouted-design@v1"),
			"run-s2": workRun("run-s2", "item-s2", "scouted-design@v1"),
		},
	}
	if p.capCheckOpen("", "", "run-fixer", WorkClaim{ItemID: "fixer-new", Keys: []string{WorkKeyFixer}}) {
		t.Fatal("zero fixer cap should hold a new fixer claim")
	}
	if got, want := p.lastCapHold, "work cap fixer (0/0)"; got != want {
		t.Fatalf("lastCapHold = %q, want %q", got, want)
	}
	if got := p.capHoldReason(); got != drainmodel.ReasonWorkCapped {
		t.Fatalf("capHoldReason = %q, want %q", got, drainmodel.ReasonWorkCapped)
	}

	// Two runs over a lowered cap of 1 keep running; a new claim on the key is held and names both.
	if !p.capCheckOpen("", "", "run-s1", WorkClaim{ItemID: "item-s1", Keys: []string{"scouted-design@v1"}}) {
		t.Fatal("an already-active run must not be held by the lowered cap")
	}
	if p.capCheckOpen("", "", "run-s3", WorkClaim{ItemID: "item-s3", Keys: []string{"scouted-design@v1"}}) {
		t.Fatal("a new claim over the lowered workflow cap should be held")
	}
	if got, want := p.lastCapHold, "work cap scouted-design@v1 (2/1)"; got != want {
		t.Fatalf("lastCapHold = %q, want %q", got, want)
	}
	if p.lastCapDeferred != "run-s1, run-s2" {
		t.Fatalf("lastCapDeferred = %q, want both holding runs", p.lastCapDeferred)
	}
}

// A claim recorded by claimCapSlot counts for the next check in the same pass.
func TestClaimedWorkSlotCountsForNextCheck(t *testing.T) {
	t.Parallel()

	p := &planner{workCaps: map[string]int{WorkKeyMechanic: 1}}
	if !p.capCheckOpen("", "", "run-m1", WorkClaim{ItemID: "alert-1", Keys: []string{WorkKeyMechanic}}) {
		t.Fatal("first mechanic run should fit under cap 1")
	}
	p.claimCapSlot("", "", "lane-m1", "mechanic", "run-m1", WorkClaim{ItemID: "alert-1", Keys: []string{WorkKeyMechanic}})
	if p.capCheckOpen("", "", "run-m2", WorkClaim{ItemID: "alert-2", Keys: []string{WorkKeyMechanic}}) {
		t.Fatal("second mechanic run should be held by the claimed slot")
	}
	if got := p.capHoldReason(); got != drainmodel.ReasonWorkCapped {
		t.Fatalf("capHoldReason = %q, want %q", got, drainmodel.ReasonWorkCapped)
	}
}
