package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/eventcontract"
	"github.com/mschulkind-oss/tillr/watch"
)

// TestShippedWatchKindsMatchManifest pins every kind a shipped rule reads to the
// embedded event contract manifest, without linking any producing utility.
func TestShippedWatchKindsMatchManifest(t *testing.T) {
	rules, err := watch.LoadRules("rules")
	if err != nil {
		t.Fatalf("LoadRules(rules): %v", err)
	}
	if len(rules) < 37 {
		t.Fatalf("want at least 37 shipped rules, got %d", len(rules))
	}
	for _, r := range rules {
		for _, k := range r.Reads.Events {
			if !eventcontract.Has(k) {
				t.Errorf("rule %q reads event kind %q which is missing from the event contract manifest", r.ID, k)
			}
		}
	}
}

func TestShippedRulesNameGateKinds(t *testing.T) {
	for _, kind := range []string{"gate.change", "gate.plan", "gate.shadow", "gate.verdict"} {
		if !eventcontract.Has(kind) {
			t.Errorf("manifest lacks %s", kind)
		}
	}
}

// TestShippedRulesRejectUnknownTillrKinds keeps the unknown-kind refusal on the
// shipped path while a repository rule may opt out with AllowUnregisteredKinds.
func TestShippedRulesRejectUnknownTillrKinds(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("rules", "drain-store-busy.toml"))
	if err != nil {
		t.Fatal(err)
	}
	doc := strings.ReplaceAll(string(raw), `events = ["drain.store-busy"]`, `events = ["bogus.never-registered"]`)
	if doc == string(raw) {
		t.Fatal("fixture rule no longer reads drain.store-busy")
	}
	if _, err := watch.LoadRuleDocument("test", []byte(doc)); err == nil || !strings.Contains(err.Error(), "bogus.never-registered") {
		t.Fatalf("an unknown tillr event kind was not refused on the shipped path: %v", err)
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "repo.toml"), []byte(strings.ReplaceAll(doc, "drain-store-busy", "repo-bogus")), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := watch.LoadRuleLayersWithOptions(nil, dir, watch.RuleLoadOptions{}); err == nil {
		t.Fatal("repository rule with an unknown kind loaded without AllowUnregisteredKinds")
	}
	if _, err := watch.LoadRuleLayersWithOptions(nil, dir, watch.RuleLoadOptions{AllowUnregisteredKinds: true}); err != nil {
		t.Fatalf("AllowUnregisteredKinds refused a repository rule: %v", err)
	}
}

// TestWatchDepsExcludeUtilityModules asserts the watcher binary and its tests
// link none of the event-owning utility modules.
func TestWatchDepsExcludeUtilityModules(t *testing.T) {
	raw, err := exec.Command("go", "list", "-deps", "-test", ".").Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok && len(ee.Stderr) > 0 {
			t.Fatalf("go list -deps -test .: %v\n%s", err, ee.Stderr)
		}
		t.Fatalf("go list -deps -test .: %v", err)
	}
	for _, pkg := range slices.Compact(slices.Sorted(slices.Values(strings.Fields(string(raw))))) {
		for _, mod := range []string{"tillr-drain", "tillr-item", "tillr-run", "tillr-land", "tillr-gate"} {
			if hasModulePrefix(pkg, "github.com/mschulkind-oss/"+mod) {
				t.Errorf("go list -deps links %s from utility module %s", pkg, mod)
			}
		}
	}
}

func hasModulePrefix(pkg, mod string) bool {
	return pkg == mod || len(pkg) > len(mod) && pkg[:len(mod)] == mod && pkg[len(mod)] == '/'
}
