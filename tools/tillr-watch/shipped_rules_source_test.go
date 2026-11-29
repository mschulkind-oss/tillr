package main

import (
	"testing"

	"github.com/mschulkind-oss/tillr/watch"
)

func TestEmbeddedRulesLoadUnchangedInStoreMode(t *testing.T) {
	rules, err := watch.LoadRulesFS(shippedRulesFS)
	if err != nil || len(rules) == 0 {
		t.Fatalf("shipped rules: n=%d err=%v", len(rules), err)
	}
	for _, r := range rules {
		if r.Source.Type != watch.RuleSourceTypeTillr || !r.Source.Implicit {
			t.Errorf("rule %q: source %+v, want the implicit tillr store source", r.ID, r.Source)
		}
		if r.Scope == "" || r.Delivery.Receiver == "" {
			t.Errorf("rule %q: empty scope %q or receiver %q", r.ID, r.Scope, r.Delivery.Receiver)
		}
	}
	// With the explicit request, a no-store load yields the same rules.
	again, err := watch.LoadRuleLayersWithOptions(shippedRulesFS, "", watch.RuleLoadOptions{NoTillrStore: true, IncludeShipped: true})
	if err != nil || len(again) != len(rules) {
		t.Fatalf("explicit no-store load: n=%d want %d err=%v", len(again), len(rules), err)
	}
	none, err := watch.LoadRuleLayersWithOptions(shippedRulesFS, "", watch.RuleLoadOptions{NoTillrStore: true})
	if err != nil || len(none) != 0 {
		t.Fatalf("default no-store load: n=%d err=%v", len(none), err)
	}
}
