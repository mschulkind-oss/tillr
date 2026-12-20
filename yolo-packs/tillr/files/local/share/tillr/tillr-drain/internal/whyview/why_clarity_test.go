package whyview

import (
	"strings"
	"testing"
)

// The goal banner names the cutoff, whether the drain progresses or stalls, and the primary
// blocker only when it is stalled.
func TestWhyGoalLineNamesStateAndBlocker(t *testing.T) {
	stalled := WhyGoal{Cutoff: "v0.9", State: "stalled", ReadyAboveCutoff: 0, PrimaryBlocker: "item-m2 held by conflict"}
	want := "goal: milestone cutoff v0.9 is stalled; ready above cutoff 0; primary blocker: item-m2 held by conflict"
	if got := stalled.Line(); got != want {
		t.Fatalf("stalled goal line = %q, want %q", got, want)
	}
	progressing := WhyGoal{Cutoff: "v0.9", State: "progressing", ReadyAboveCutoff: 2}
	if got := progressing.Line(); strings.Contains(got, "blocker") {
		t.Fatalf("progressing goal line names a blocker: %q", got)
	}
}

// A questions index saved at an older trunk is stale, and the human line and the machine flag
// say so; a current index carries neither.
func TestQuestionsIndexStatusFlagsStaleIndex(t *testing.T) {
	stale := QuestionsIndexStatus{SavedTrunk: "aaa", Trunk: "bbb", Stale: true}
	if line := stale.Line(); !strings.Contains(line, "stale") || !strings.Contains(line, "aaa") || !strings.Contains(line, "bbb") {
		t.Fatalf("stale line = %q, want stale warning naming both commits", line)
	}
	current := QuestionsIndexStatus{SavedTrunk: "bbb", Trunk: "bbb"}
	if line := current.Line(); line != "" {
		t.Fatalf("current index line = %q, want empty", line)
	}
}
