package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

func writeHeavyCadencePolicy(t *testing.T, root string, intervalMinutes, commitThreshold int) {
	t.Helper()
	dir := filepath.Join(root, "config", "tillr")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	policy := []byte(`{"heavy_cadence":{"interval_minutes":` + strconv.Itoa(intervalMinutes) + `,"commit_threshold":` + strconv.Itoa(commitThreshold) + `}}`)
	if err := os.WriteFile(filepath.Join(dir, "gate-policy.json"), policy, 0o644); err != nil {
		t.Fatal(err)
	}
}

func trunkProofLagRule(t *testing.T, rules []watch.Rule) watch.Rule {
	t.Helper()
	idx := slices.IndexFunc(rules, func(rule watch.Rule) bool { return rule.ID == "trunk-proof-lag" })
	if idx < 0 {
		t.Fatal("missing trunk-proof-lag rule")
	}
	return rules[idx]
}

func TestLoadCLIRulesDerivesTrunkProofLagFromHeavyCadence(t *testing.T) {
	root := t.TempDir()
	writeHeavyCadencePolicy(t, root, 120, 30)

	rules, err := loadCLIRules("", root, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if got := trunkProofLagRule(t, rules).When.ThresholdDuration; got != 150*time.Minute {
		t.Fatalf("trunk-proof-lag threshold = %s, want 150m for 120m heavy cadence plus 30m grace", got)
	}

	writeHeavyCadencePolicy(t, root, 180, 30)
	rules, err = loadCLIRules("", root, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if got := trunkProofLagRule(t, rules).When.ThresholdDuration; got != 210*time.Minute {
		t.Fatalf("trunk-proof-lag threshold after policy change = %s, want 210m", got)
	}
}

func TestLoadCLIRulesKeepsDefaultWithoutCadenceInterval(t *testing.T) {
	root := t.TempDir()
	writeHeavyCadencePolicy(t, root, 0, 30)

	rules, err := loadCLIRules("", root, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if got := trunkProofLagRule(t, rules).When.ThresholdDuration; got != 95*time.Minute {
		t.Fatalf("trunk-proof-lag threshold = %s, want shipped 95m default", got)
	}
}

func TestRuleTuneOverridesDerivedTrunkProofLag(t *testing.T) {
	root := t.TempDir()
	writeHeavyCadencePolicy(t, root, 120, 30)
	rules, err := loadCLIRules("", root, "", false)
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	rs := watch.RuleStore{Store: s, FileRules: rules}
	if err := rs.Tune(ctx, "trunk-proof-lag", []string{`when.threshold_duration="45m"`}, "operator"); err != nil {
		t.Fatal(err)
	}
	var effective []watch.Rule
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		var err error
		effective, err = watch.ReadEffectiveRules(rd, rules)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	got := trunkProofLagRule(t, effective)
	if got.When.ThresholdDuration != 45*time.Minute {
		t.Fatalf("tuned trunk-proof-lag threshold = %s, want 45m", got.When.ThresholdDuration)
	}
	if got.Origin() != watch.RuleSourceStore {
		t.Fatalf("tuned trunk-proof-lag origin = %q, want %q", got.Origin(), watch.RuleSourceStore)
	}
}
