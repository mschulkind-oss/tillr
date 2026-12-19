package drainmodel

import "testing"

func TestResumedRunIDSuffixSurvivesNodeSuffix(t *testing.T) {
	if !IsResumedRunID("run-item-a1-r1-n2") {
		t.Fatal("a resumed run id with a node suffix must be recognised")
	}
	if IsResumedRunID("run-item-a1-n2") {
		t.Fatal("a plain node run id is not a resumed run id")
	}
	if got := ResumedRunID("item", "run-item-a1-r1-n2"); got != "run-item-a1-r2" {
		t.Fatalf("ResumedRunID = %q, want run-item-a1-r2", got)
	}
}

func TestResumedNodeRunIDTakesResumeStem(t *testing.T) {
	if got := ResumedNodeRunID("run-item-a1-r1-n2", "run-item-a1-n3"); got != "run-item-a1-r1-n3" {
		t.Fatalf("ResumedNodeRunID = %q, want run-item-a1-r1-n3", got)
	}
	if got := ResumedNodeRunID("run-item-a1-n2", "run-item-a1-n3"); got != "run-item-a1-n3" {
		t.Fatalf("a plain run id must leave the node id alone, got %q", got)
	}
}
