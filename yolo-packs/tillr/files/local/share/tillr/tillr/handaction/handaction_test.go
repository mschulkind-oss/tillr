package handaction

import "testing"

func TestForRecordsAKindOnlyForTheOperator(t *testing.T) {
	if got := For("operator", 0, ClearFault); got != ClearFault {
		t.Fatalf("operator default = %v", got)
	}
	if got := For("Operator", MoveBlocker, ClearFault); got != MoveBlocker {
		t.Fatalf("stated kind = %v", got)
	}
	if got := For("owner", MoveBlocker, ClearFault); got != 0 {
		t.Fatalf("owner = %v", got)
	}
}

func TestParseAcceptsOnlyTheSevenKinds(t *testing.T) {
	for _, ok := range []string{"", "1", "7"} {
		if _, err := Parse(ok); err != nil {
			t.Errorf("Parse(%q): %v", ok, err)
		}
	}
	for _, bad := range []string{"0", "8", "x"} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("Parse(%q) accepted", bad)
		}
	}
}

func TestSummaryNamesEachKindWithACount(t *testing.T) {
	if got := (Counts{}).Summary(); got != "none" {
		t.Fatal(got)
	}
	if got := (Counts{ClearFault: 2, FileReadyWork: 1}).Summary(); got != "2 clear-fault (4), 1 file-ready-work (7)" {
		t.Fatal(got)
	}
}
