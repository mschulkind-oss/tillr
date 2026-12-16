package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestParseLoopDispatchScopeSpec(t *testing.T) {
	t.Parallel()

	spec, err := parseLoopDispatchScopeSpec("requests")
	if err != nil || !slices.Equal(spec.sources, runtimeconfig.RequestIntakeSources) || !spec.resetRules {
		t.Fatalf("requests spec = (%+v, %v)", spec, err)
	}
	spec, err = parseLoopDispatchScopeSpec("interrupt")
	if err != nil || !slices.Equal(spec.sources, runtimeconfig.InterruptIntakeSources) || !spec.resetRules {
		t.Fatalf("interrupt spec = (%+v, %v)", spec, err)
	}
	spec, err = parseLoopDispatchScopeSpec("none")
	if err != nil || len(spec.sources) != 0 || spec.rules == nil || *spec.rules.SafetyRepairs || *spec.rules.UpstreamDeps {
		t.Fatalf("none spec = (%+v, %v)", spec, err)
	}
	spec, err = parseLoopDispatchScopeSpec("only:item-1, item-2")
	if err != nil || !spec.setOnlyIDs || !slices.Equal(spec.onlyIDs, []string{"item-1", "item-2"}) || len(spec.sources) != 0 || spec.rules == nil || *spec.rules.Followups {
		t.Fatalf("only spec = (%+v, %v)", spec, err)
	}
	spec, err = parseLoopDispatchScopeSpec("sources:request,idea")
	if err != nil || !slices.Equal(spec.sources, []string{definition.IntakeSourceRequest, definition.IntakeSourceIdea}) {
		t.Fatalf("sources spec = (%+v, %v)", spec, err)
	}
	spec, err = parseLoopDispatchScopeSpec("all")
	if err != nil || !spec.clearAll {
		t.Fatalf("all spec = (%+v, %v)", spec, err)
	}

	for _, bad := range []string{"", "bogus", "only:", "sources:", "sources:none,request", "sources:not-a-source"} {
		if _, err := parseLoopDispatchScopeSpec(bad); err == nil {
			t.Fatalf("parseLoopDispatchScopeSpec(%q) = nil, want error", bad)
		}
	}
}

func TestLoopCheckAndApplyDispatchScope(t *testing.T) {
	_ = event.Register(runtimeconfig.ChangedKind, "tillr-drain")
	ctx := context.Background()
	root, storePath := configFixture(t)
	polPath := filepath.Join(root, "policy.json")
	if err := os.WriteFile(polPath, []byte(`{"default_backend":"pi","backends":{"pi":{"adapter":"true","model":"m"}},"seats":{"build":"pi"}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// --check --dispatch-scope requests succeeds without mutating the store.
	if code, out := loopFaceOutcome(t, []string{"--root", root, "--store", storePath, "--policy", polPath, "--gate", "true", "--land", "true", "--verdict", "true", "--check", "--dispatch-scope", "requests"}); code != 0 {
		t.Fatalf("loop --check --dispatch-scope requests = (%d, %s), want 0", code, out)
	}
	if _, set, err := runtimeconfig.ReadDispatchIntakeSourcesPresence(ctx, storePath); err != nil || set {
		t.Fatalf("ReadDispatchIntakeSourcesPresence after --check = (set=%v, err=%v), want (false, nil)", set, err)
	}

	// --check --dispatch-scope bogus fails cleanly.
	if code, _ := loopFaceOutcome(t, []string{"--root", root, "--store", storePath, "--policy", polPath, "--gate", "true", "--land", "true", "--verdict", "true", "--check", "--dispatch-scope", "bogus"}); code == 0 {
		t.Fatal("loop --check --dispatch-scope bogus = 0, want failure")
	}

	// applyLoopDispatchScope persists only:<id> before tick 1.
	st, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()

	spec, err := parseLoopDispatchScopeSpec("only:item-92")
	if err != nil {
		t.Fatal(err)
	}
	if err := applyLoopDispatchScope(ctx, filepath.Clean(storePath), spec, time.Now().UTC()); err != nil {
		t.Fatalf("applyLoopDispatchScope: %v", err)
	}
	sources, set, err := runtimeconfig.ReadDispatchIntakeSourcesPresence(ctx, storePath)
	if err != nil || !set || len(sources) != 0 {
		t.Fatalf("sources after only:item-92 = (%v, %v, %v)", sources, set, err)
	}
	unpaused, err := runtimeconfig.ReadDispatchScopeUnpaused(ctx, storePath)
	if err != nil || !slices.Equal(unpaused, []string{"item-92"}) {
		t.Fatalf("unpaused after only:item-92 = (%v, %v)", unpaused, err)
	}
	rules, err := runtimeconfig.ReadDispatchScopeRules(ctx, storePath)
	if err != nil || rules == nil || rules.SafetyRepairs == nil || *rules.SafetyRepairs {
		t.Fatalf("rules after only:item-92 = (%+v, %v)", rules, err)
	}
}
