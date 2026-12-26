package trunkclaim

import (
	"strings"
	"testing"
)

// TestBriefTriggerNamesWhatRaisedTheCheck pins the truthful trigger: a pre-dispatch claim names
// its screening lead, a post-obstacle claim keeps the original sentence, and the verifier's
// instructions survive either way.
func TestBriefTriggerNamesWhatRaisedTheCheck(t *testing.T) {
	base := Claim{ItemID: "item-x", RunID: "preflight-run-x", Target: "/repo", Head: "abc", Tree: "def", Output: "/out/eval.output", Seats: "seats", Commits: []string{"123"}}
	const postObstacle = "A worker or a design seat claims the trunk already satisfies this item."

	plain := Brief(base)
	if !strings.Contains(plain, postObstacle) {
		t.Fatalf("empty trigger changed the post-obstacle wording:\n%s", plain)
	}

	pre := base
	pre.Trigger = "Pre-dispatch trunk screening matched 1 candidate trunk commit lead(s) before launching a worker."
	brief := Brief(pre)
	if !strings.Contains(brief, pre.Trigger) {
		t.Fatalf("trigger missing from brief:\n%s", brief)
	}
	if strings.Contains(brief, postObstacle) {
		t.Fatalf("pre-dispatch brief still claims a worker or design seat raised it:\n%s", brief)
	}
	if !strings.Contains(brief, "Act as an independent read-only verifier") || !strings.Contains(brief, "leads, not proof") {
		t.Fatalf("trigger dropped the verifier instructions:\n%s", brief)
	}
}
