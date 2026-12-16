package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var _ = os.Getenv("TILLR_GATE_EDGE_INPUTS")

const (
	maxAgentGuideBytes = 6000
	maxAgentGuideLines = 70
)

func withinAgentGuideBudget(text string, maxBytes, maxLines int) bool {
	return len(text) <= maxBytes && strings.Count(text, "\n")+1 <= maxLines
}

func TestAgentGuideBudget(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(filepath.Join(root, "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !withinAgentGuideBudget(string(content), maxAgentGuideBytes, maxAgentGuideLines) {
		t.Fatalf("AGENTS.md exceeds budget: %d bytes, %d lines; limits are %d bytes and %d lines",
			len(content), strings.Count(string(content), "\n")+1, maxAgentGuideBytes, maxAgentGuideLines)
	}
}

func TestAgentGuideBudgetRejectsAccretion(t *testing.T) {
	if withinAgentGuideBudget("brief!", 5, 1) {
		t.Fatal("accepted content over the byte ceiling")
	}
	if withinAgentGuideBudget("a\nb", 10, 1) {
		t.Fatal("accepted content over the line ceiling")
	}
}
