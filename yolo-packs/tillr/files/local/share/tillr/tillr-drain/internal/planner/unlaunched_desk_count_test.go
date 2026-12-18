package planner

import "testing"

// TestDocumentDeskCountSkipsUnlaunchedStageFailedClaims reproduces a desk lane leased to an
// unlaunched stage-failed claim. The lane is still held in the lane projection, but the claim
// holds no agent, so it must not take a document-desk berth from the ordinary pool cap.
func TestDocumentDeskCountSkipsUnlaunchedStageFailedClaims(t *testing.T) {
	const desk = "desk-example"
	const live = "desk-other"
	p := &planner{
		Held:            map[string]bool{desk: true, live: true},
		unlaunchedLanes: map[string]bool{desk: true},
		Assigned:        map[string]bool{},
	}
	if got := p.documentDeskCount(); got != 1 {
		t.Fatalf("documentDeskCount = %d, want 1 (only the live desk lease counts)", got)
	}
	if p.Held[desk] != true {
		t.Fatal("documentDeskCount must not clear the lane lease itself")
	}
	p.unlaunchedLanes = nil
	if got := p.documentDeskCount(); got != 2 {
		t.Fatalf("documentDeskCount without unlaunched claims = %d, want 2", got)
	}
}
