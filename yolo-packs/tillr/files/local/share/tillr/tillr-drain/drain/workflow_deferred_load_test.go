package drain

import "testing"

// selectWorkflowDeferred must resolve generated-repair rows without touching the reader, so
// the planner can call it inside the read transaction and run the workflow load after it ends.
func TestSelectWorkflowDeferredLoadsOutsideReader(t *testing.T) {
	root := t.TempDir()
	row := itemRow{ItemID: "fixer-main-abc", Seat: "build"}
	load := selectWorkflowDeferred(nil, root, row, map[string]string{}, nil)
	if load == nil {
		t.Fatal("selectWorkflowDeferred returned a nil loader")
	}
	w, selected, source, err := load()
	wantW, wantSelected, wantSource, wantErr := selectWorkflow(nil, root, row, map[string]string{}, nil)
	if (err == nil) != (wantErr == nil) || selected != wantSelected || source != wantSource {
		t.Fatalf("deferred = (%q, %q, %v), direct = (%q, %q, %v)", selected, source, err, wantSelected, wantSource, wantErr)
	}
	if (w == nil) != (wantW == nil) || (w != nil && len(w.Stages) != len(wantW.Stages)) {
		t.Fatalf("deferred workflow %v differs from direct %v", w, wantW)
	}
}
