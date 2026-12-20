package main

import (
	"bytes"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/watch"
)

// TestDrainRestartUnansweredRuleGroupsByRole pins the single-episode rule: one unanswered
// drain restart stretch is one role-grouped duration episode measured from oldest_pending_id,
// so a later drain.restart-request cannot open a second alert or reset the 35-minute clock.
func TestDrainRestartUnansweredRuleGroupsByRole(t *testing.T) {
	const (
		id       = "drain-restart-unanswered"
		rulePath = "rules/drain-restart-unanswered.toml"
	)
	rawRule, err := os.ReadFile(rulePath)
	if err != nil {
		t.Fatal(err)
	}
	fileRules, err := watch.LoadRuleDocument(rulePath, rawRule)
	if err != nil {
		t.Fatal(err)
	}
	if len(fileRules) != 1 || fileRules[0].ID != id {
		t.Fatalf("loaded rules from %s = %+v, want single %s rule", rulePath, fileRules, id)
	}
	rules, err := watch.LoadRules("rules")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(rules, func(rule watch.Rule) bool { return rule.ID == id }) {
		t.Fatalf("missing %s rule", id)
	}
	raw := string(rawRule)
	for _, want := range []string{
		`group_by = "role"`,
		`threshold_duration = "35m"`,
		`request_id = "oldest_pending_id"`,
		`event.id == event.oldest_pending_id`,
		`empty(event.oldest_pending_id)`,
	} {
		if !strings.Contains(raw, want) {
			t.Fatalf("%s missing %q", rulePath, want)
		}
	}
	if strings.Contains(raw, `group_by = "object_id"`) {
		t.Fatalf("%s still groups by object_id: one alert per request", rulePath)
	}
	var lintOut, lintErr bytes.Buffer
	if code := run(t.Context(), []string{"lint", "../.."}, &lintOut, &lintErr); code != 0 {
		t.Fatalf("tillr watch lint failed (%d): stdout=%q stderr=%q", code, lintOut.String(), lintErr.String())
	}
}
