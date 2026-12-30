package flowgraph

import "testing"

func TestWorkflowMatchesSelection(t *testing.T) {
	w := &Workflow{Name: "work-then-judge", Version: 1, Revision: 3}
	if got := CanonicalWorkflowRef(w); got != "work-then-judge@v1" {
		t.Fatalf("CanonicalWorkflowRef = %q, want work-then-judge@v1", got)
	}
	for _, tc := range []struct {
		ref string
		w   *Workflow
		ok  bool
	}{
		{"work-then-judge@v1", w, true},
		{"work-then-judge@v2", w, false},
		{"single-worker@v1", w, false},
		{"work-then-judge", w, false},
		{"", w, false},
		{"work-then-judge@v1", nil, false},
		{"work-then-judge@v1", &Workflow{Name: w.Name}, false},
	} {
		if got := WorkflowMatchesSelection(tc.ref, tc.w); got != tc.ok {
			t.Errorf("WorkflowMatchesSelection(%q, %+v) = %v, want %v", tc.ref, tc.w, got, tc.ok)
		}
	}
}
