package policy

import (
	"strings"
	"testing"
)

func TestJudgeOverlapEnforced(t *testing.T) {
	p := Policy{
		SeatLists: map[string][]string{
			"design": {"claude-a", "gemini-a"},
			"review": {"codex-a"},
		},
		Seats: map[string]string{
			"design": "claude-a",
			"review": "codex-a",
		},
		Backends: map[string]Backend{
			"claude-a":    {Adapter: "tools/tillr-run/backends/claude", Model: "claude-sonnet-4"},
			"gemini-a":    {Adapter: "tools/tillr-run/backends/gemini", Model: "gemini-2.5-pro"},
			"codex-a":     {Adapter: "tools/tillr-run/backends/codex", Model: "gpt-5"},
			"codex-clone": {Adapter: "tools/tillr-run/backends/codex", Model: "gpt-5"},
		},
	}

	if err := p.CheckCompetitionJudgeOverlap("codex-a", []string{"claude-a", "gemini-a"}); err != nil {
		t.Fatalf("disjoint backends returned error: %v", err)
	}
	if err := p.CheckCompetitionJudgeOverlap("codex-a", []string{"claude-a", "codex-clone"}); err == nil || !strings.Contains(err.Error(), "competition-judge-overlap") {
		t.Fatalf("expected competition-judge-overlap for matching (adapter, model), got %v", err)
	}
	if err := p.CheckCompetitionSeatOverlap("item-1", "review", []string{"design"}); err != nil {
		t.Fatalf("disjoint seats returned error: %v", err)
	}
	p.SeatLists["design"] = append(p.SeatLists["design"], "codex-clone")
	if err := p.CheckCompetitionSeatOverlap("item-1", "review", []string{"design"}); err == nil || !strings.Contains(err.Error(), "competition-judge-overlap") {
		t.Fatalf("expected competition-judge-overlap for overlapping seat, got %v", err)
	}
}

func TestWithoutReplacementSeatListsDraw(t *testing.T) {
	p := Policy{
		SeatLists: map[string][]string{
			"design": {"b1", "b2", "b3"},
		},
		Seats: map[string]string{
			"design": "b1",
		},
	}
	shut := map[string]bool{"b2": true}
	used := map[string]int{}

	draw := func() string {
		got := p.DrawSeatBackendWithoutReplacement("item-1", "design", used, shut)
		used[got]++
		return got
	}

	// Open backends are b1 and b3; first two draws must be b1, b3 without repeating b1.
	if g1, g2 := draw(), draw(); g1 != "b1" || g2 != "b3" {
		t.Fatalf("first two draws = (%q, %q), want (b1, b3)", g1, g2)
	}
	// Third draw wraps around after all open backends were used once.
	if g3 := draw(); g3 != "b1" {
		t.Fatalf("third draw = %q, want b1", g3)
	}
}
