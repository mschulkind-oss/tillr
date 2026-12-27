package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestRepoBriefTellsDrainWorkersToRunArchitectureTest pins the paragraph of this
// repository's brief template that tells plan/verify seats about TestArchitecture and pins
// the tools/gate/checks/drain-architecture.json offer-check declaration that enforces it
// on the build seat before candidate intake.
func TestRepoBriefTellsDrainWorkersToRunArchitectureTest(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "config", "tillr", "brief-template.md"))
	if err != nil {
		t.Fatal(err)
	}
	brief := string(raw)
	const command = "`go -C tools/tillr-drain test . -run '^TestArchitecture$'`"
	for _, want := range []string{
		"**The drain has an architecture test.**",
		"- **plan:** a piece that writes under `tools/tillr-drain` names these rules in its prompt.",
		"- **verify:** run " + command + " as one of your own checks.",
		"no new domain `.go`\nfile in `drain/`",
		"forwarding wrappers of at most 10\nlines",
		"`struct Loop` stays under its field and mutex ceilings",
		"Never raise or weaken a ceiling or rule in that test",
	} {
		if !strings.Contains(brief, want) {
			t.Errorf("config/tillr/brief-template.md omits %q", want)
		}
	}
	if strings.Contains(brief, "- **build:**") {
		t.Errorf("config/tillr/brief-template.md still carries retired build-seat TestArchitecture prose")
	}
	// The paragraph belongs in the scope section every seat reads, ahead of the seat list.
	if strings.Index(brief, "**The drain has an architecture test.**") > strings.Index(brief, "## Seats") {
		t.Errorf("architecture-test paragraph must precede ## Seats")
	}
	for _, want := range []string{
		"just fast-checks",
		"TestClassificationScanGoSites",
		"TestEdgesFileHonestAndEnvRead",
		"TestNameOnlyInOneConstantAndOnlyLifecycleConsumers",
		"TestEveryStoreProgramFlushesTheSQLiteTraceOnExit",
	} {
		if !strings.Contains(brief, want) {
			t.Errorf("config/tillr/brief-template.md omits %q", want)
		}
	}

	checkRaw, err := os.ReadFile(filepath.Join("..", "..", "tools", "gate", "checks", "drain-architecture.json"))
	if err != nil {
		t.Fatal(err)
	}
	var decl struct {
		ID        string   `json:"id"`
		Command   []string `json:"command"`
		Scope     string   `json:"scope"`
		Tier      string   `json:"tier"`
		Offer     *bool    `json:"offer"`
		BudgetMS  int      `json:"budget_ms"`
		TimeoutMS int      `json:"timeout_ms"`
		Reads     []string `json:"reads"`
	}
	if err := json.Unmarshal(checkRaw, &decl); err != nil {
		t.Fatalf("parse drain-architecture.json: %v", err)
	}
	wantCmd := []string{"go", "-C", "tools/tillr-drain", "test", ".", "-run", "^TestArchitecture$"}
	if decl.ID != "drain-architecture" || decl.Scope != "tree" || decl.Tier != "heavy" ||
		decl.Offer == nil || !*decl.Offer || decl.BudgetMS != 3000 || decl.TimeoutMS != 90000 ||
		!slices.Equal(decl.Command, wantCmd) || (!slices.Contains(decl.Reads, "tools/tillr-drain/") && !slices.Contains(decl.Reads, "tools/")) {
		t.Fatalf("unexpected drain-architecture.json declaration: %+v", decl)
	}
}
