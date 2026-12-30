package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/heavy"
	"github.com/mschulkind-oss/tillr/store"
)

func runDispatchScopeFace(t *testing.T, args ...string) (int, string) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	done := make(chan string)
	go func() { b, _ := io.ReadAll(r); done <- string(b) }()
	code := dispatchScopeFace(args)
	os.Stdout = old
	_ = w.Close()
	return code, <-done
}

func TestDispatchScopeFaceRoundTripAndConfigReset(t *testing.T) {
	root, storePath := configFixture(t)

	code, raw := runDispatchScopeFace(t, "--root", root, "--store", storePath, "--status", "--json")
	if code != 0 {
		t.Fatalf("status exit %d: %s", code, raw)
	}
	var st dispatchScopeOutput
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		t.Fatal(err)
	}
	if st.Mode != "all" || len(st.Sources) != 0 {
		t.Fatalf("initial status = %+v, want mode=all", st)
	}

	code, raw = runDispatchScopeFace(t, "--root", root, "--store", storePath, "--interrupt", "--json")
	if code != 0 {
		t.Fatalf("interrupt exit %d: %s", code, raw)
	}
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		t.Fatal(err)
	}
	wantInterrupt := []string{"request", "idea", "comment", "doc-triage"}
	if st.Mode != "scoped" || !st.Changed || !slices.Equal(st.Sources, wantInterrupt) {
		t.Fatalf("interrupt output = %+v, want scoped %v", st, wantInterrupt)
	}

	cfg := configJSON(t, root, storePath)[runtimeconfig.DispatchIntakeSources]
	if cfg.Source != "operator" {
		t.Fatalf("config dispatch_intake_sources = %+v, want operator", cfg)
	}
	code, text := runConfigFace(t, "--root", root, "--store", storePath)
	if code != 0 || !strings.Contains(text, "dispatch_intake_sources request, idea, comment, doc-triage") {
		t.Fatalf("config text exit %d:\n%s", code, text)
	}

	code, raw = runDispatchScopeFace(t, "--root", root, "--store", storePath, "--sources", "request, idea", "--json")
	if code != 0 {
		t.Fatalf("sources exit %d: %s", code, raw)
	}
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(st.Sources, []string{"request", "idea"}) {
		t.Fatalf("sources output = %+v, want [request idea]", st)
	}

	if code, out := runConfigFace(t, "--root", root, "--store", storePath, "--reset", "dispatch"); code != 0 {
		t.Fatalf("config --reset dispatch exit %d: %s", code, out)
	}
	code, raw = runDispatchScopeFace(t, "--root", root, "--store", storePath, "--status", "--json")
	if code != 0 {
		t.Fatalf("status after reset exit %d: %s", code, raw)
	}
	st = dispatchScopeOutput{}
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		t.Fatal(err)
	}
	if st.Mode != "all" || len(st.Sources) != 0 {
		t.Fatalf("after reset status = %+v, want mode=all", st)
	}

	// Set again and clear with --all.
	if code, out := runDispatchScopeFace(t, "--root", root, "--store", storePath, "--interrupt"); code != 0 {
		t.Fatalf("interrupt text exit %d: %s", code, out)
	}
	code, raw = runDispatchScopeFace(t, "--root", root, "--store", storePath, "--all", "--json")
	if code != 0 {
		t.Fatalf("all exit %d: %s", code, raw)
	}
	st = dispatchScopeOutput{}
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		t.Fatal(err)
	}
	if st.Mode != "all" || !st.Changed {
		t.Fatalf("--all output = %+v, want mode=all changed=true", st)
	}

	// Restrict to request, then manually unpause and repause individual targets without widening sources.
	if code, out := runDispatchScopeFace(t, "--root", root, "--store", storePath, "--sources", "request"); code != 0 {
		t.Fatalf("--sources request exit %d: %s", code, out)
	}
	code, raw = runDispatchScopeFace(t, "--root", root, "--store", storePath, "--unpause", "heavy-repair-1, alrt-abc", "--json")
	if code != 0 {
		t.Fatalf("--unpause exit %d: %s", code, raw)
	}
	st = dispatchScopeOutput{}
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		t.Fatal(err)
	}
	if st.Mode != "scoped" || !st.Changed || !slices.Equal(st.Sources, []string{"request"}) || !slices.Equal(st.Unpaused, []string{"alrt-abc", "heavy-repair-1"}) {
		t.Fatalf("--unpause output = %+v, want scoped [request] and unpaused [alrt-abc heavy-repair-1]", st)
	}

	code, text = runDispatchScopeFace(t, "--root", root, "--store", storePath, "--status")
	if code != 0 || !strings.Contains(text, "manually unpaused targets: alrt-abc, heavy-repair-1") {
		t.Fatalf("--status text exit %d:\n%s", code, text)
	}

	code, raw = runDispatchScopeFace(t, "--root", root, "--store", storePath, "--repause", "alrt-abc", "--json")
	if code != 0 {
		t.Fatalf("--repause exit %d: %s", code, raw)
	}
	st = dispatchScopeOutput{}
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		t.Fatal(err)
	}
	if !st.Changed || !slices.Equal(st.Sources, []string{"request"}) || !slices.Equal(st.Unpaused, []string{"heavy-repair-1"}) {
		t.Fatalf("--repause output = %+v, want sources [request] and unpaused [heavy-repair-1]", st)
	}
}

func TestDispatchScopeFaceRoadmapFocus(t *testing.T) {
	root, storePath := configFixture(t)

	code, raw := runDispatchScopeFace(t, "--root", root, "--store", storePath, "--roadmap", "docs/tillr/roadmap.md", "--roadmap", "./docs/tillr/roadmap.md", "--json")
	if code != 0 {
		t.Fatalf("--roadmap exit %d: %s", code, raw)
	}
	var st dispatchScopeOutput
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		t.Fatal(err)
	}
	wantSources := []string{"request", "idea", "comment", "doc-triage"}
	if st.Mode != "scoped" || !st.Changed || !slices.Equal(st.Roadmaps, []string{"docs/tillr/roadmap.md"}) || !slices.Equal(st.Sources, wantSources) {
		t.Fatalf("--roadmap output = %+v, want scoped sources %v and roadmaps [docs/tillr/roadmap.md]", st, wantSources)
	}

	code, text := runDispatchScopeFace(t, "--root", root, "--store", storePath, "--status")
	if code != 0 || !strings.Contains(text, "roadmap focus: docs/tillr/roadmap.md") {
		t.Fatalf("--status text exit %d:\n%s", code, text)
	}

	if code, out := runDispatchScopeFace(t, "--root", root, "--store", storePath, "--roadmap", "docs/tillr/roadmap.md", "--clear-roadmaps"); code == 0 {
		t.Fatalf("--roadmap with --clear-roadmaps exit 0, want usage error: %s", out)
	}

	code, raw = runDispatchScopeFace(t, "--root", root, "--store", storePath, "--clear-roadmaps", "--json")
	if code != 0 {
		t.Fatalf("--clear-roadmaps exit %d: %s", code, raw)
	}
	st = dispatchScopeOutput{}
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		t.Fatal(err)
	}
	if st.Mode != "all" || !st.Changed || len(st.Roadmaps) != 0 || len(st.Sources) != 0 {
		t.Fatalf("--clear-roadmaps output = %+v, want mode=all with roadmaps cleared", st)
	}
}

func TestDispatchScopeFaceAllClearsRoadmapFocus(t *testing.T) {
	root, storePath := configFixture(t)

	if code, raw := runDispatchScopeFace(t, "--root", root, "--store", storePath, "--roadmap", "docs/tillr/roadmap.md", "--json"); code != 0 {
		t.Fatalf("--roadmap exit %d: %s", code, raw)
	}
	code, raw := runDispatchScopeFace(t, "--root", root, "--store", storePath, "--all", "--json")
	if code != 0 {
		t.Fatalf("--all exit %d: %s", code, raw)
	}
	var st dispatchScopeOutput
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		t.Fatal(err)
	}
	if st.Mode != "all" || !st.Changed || len(st.Roadmaps) != 0 || len(st.Sources) != 0 {
		t.Fatalf("--all output = %+v, want mode=all with roadmap focus and sources cleared", st)
	}
}

func TestDispatchScopeFaceOnlyRequestsAndRules(t *testing.T) {
	root, storePath := configFixture(t)

	// --only sets mode=only, sources=[], unpaused=[a,b], and defaults all rules to false.
	code, raw := runDispatchScopeFace(t, "--root", root, "--store", storePath, "--only", "item-b,item-a", "--json")
	if code != 0 {
		t.Fatalf("--only exit %d: %s", code, raw)
	}
	var st dispatchScopeOutput
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		t.Fatal(err)
	}
	if st.Mode != "only" || len(st.Sources) != 0 || !slices.Equal(st.Unpaused, []string{"item-a", "item-b"}) {
		t.Fatalf("--only output = %+v", st)
	}
	if st.Rules.SafetyRepairs || st.Rules.UpstreamDeps || st.Rules.SplitChildren || st.Rules.Followups {
		t.Fatalf("--only default rules = %+v, want all false", st.Rules)
	}

	// --add and --remove mutate the explicit pool without changing mode.
	if code, raw = runDispatchScopeFace(t, "--root", root, "--store", storePath, "--add", "item-c", "--json"); code != 0 {
		t.Fatalf("--add exit %d: %s", code, raw)
	}
	_ = json.Unmarshal([]byte(raw), &st)
	if !slices.Equal(st.Unpaused, []string{"item-a", "item-b", "item-c"}) || st.Mode != "only" {
		t.Fatalf("after --add = %+v", st)
	}
	if code, raw = runDispatchScopeFace(t, "--root", root, "--store", storePath, "--remove", "item-b", "--json"); code != 0 {
		t.Fatalf("--remove exit %d: %s", code, raw)
	}
	_ = json.Unmarshal([]byte(raw), &st)
	if !slices.Equal(st.Unpaused, []string{"item-a", "item-c"}) || st.Mode != "only" {
		t.Fatalf("after --remove = %+v", st)
	}

	// --sources none with --deps=true enables only upstream_deps.
	if code, raw = runDispatchScopeFace(t, "--root", root, "--store", storePath, "--sources", "none", "--deps=true", "--json"); code != 0 {
		t.Fatalf("--sources none --deps=true exit %d: %s", code, raw)
	}
	_ = json.Unmarshal([]byte(raw), &st)
	if st.Mode != "only" || !st.Rules.UpstreamDeps || st.Rules.SafetyRepairs || st.Rules.SplitChildren || st.Rules.Followups {
		t.Fatalf("--sources none --deps=true = %+v", st)
	}

	// --requests sets sources=[request] and defaults rules to true unless overridden.
	if code, raw = runDispatchScopeFace(t, "--root", root, "--store", storePath, "--requests", "--splits=false", "--json"); code != 0 {
		t.Fatalf("--requests exit %d: %s", code, raw)
	}
	_ = json.Unmarshal([]byte(raw), &st)
	if st.Mode != "scoped" || !slices.Equal(st.Sources, []string{"request"}) || !st.Rules.SafetyRepairs || !st.Rules.UpstreamDeps || st.Rules.SplitChildren || !st.Rules.Followups {
		t.Fatalf("--requests --splits=false = %+v", st)
	}

	// --all clears sources, rules, and roadmaps.
	if code, raw = runDispatchScopeFace(t, "--root", root, "--store", storePath, "--all", "--json"); code != 0 {
		t.Fatalf("--all exit %d: %s", code, raw)
	}
	_ = json.Unmarshal([]byte(raw), &st)
	if st.Mode != "all" || !st.Rules.SafetyRepairs || !st.Rules.SplitChildren {
		t.Fatalf("--all = %+v", st)
	}

	// Invalid combinations must fail.
	for _, bad := range [][]string{
		{"--root", root, "--store", storePath, "--requests", "--only", "a"},
		{"--root", root, "--store", storePath, "--sources", "none,request"},
		{"--root", root, "--store", storePath, "--all", "--deps=false"},
		{"--root", root, "--store", storePath, "--only", ""},
	} {
		if c, out := runDispatchScopeFace(t, bad...); c == 0 {
			t.Fatalf("expected failure for %v, got exit 0: %s", bad, out)
		}
	}
}

func TestPilotAdmissionScopeRoundTrip(t *testing.T) {
	ctx := context.Background()
	root, path := configFixture(t)
	s, err := store.Open(ctx, path, false)
	if err != nil {
		t.Fatal(err)
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := heavy.ReplaceRoadmapMilestones(tx, nil, []heavy.RoadmapMilestone{{ID: "ms-pilot", Heading: "Pilot", RoadmapFile: "docs/roadmap.md", Position: 1}, {ID: "ms-backlog", Heading: "Backlog", RoadmapFile: "docs/roadmap.md", Position: 2}}); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at,rank,roadmap_file,roadmap_milestone,intake_source,repair_kind,express,trunk_repair) VALUES
  ('pilot-a','a','in-queue',1,'r-00010','docs/roadmap.md','Pilot','','',0,0),
  ('pilot-b','b','in-queue',1,'r-00020','docs/roadmap.md','Pilot','','',0,0),
  ('ordinary','o','in-queue',1,'r-00030','docs/roadmap.md','Backlog','','',0,0),
  ('express','e','in-queue',1,'','','','request','',1,0),
  ('global-defect','d','in-queue',1,'','','','generated','defect',0,0),
  ('linked-repair','d','in-queue',1,'','','','generated','defect',0,0),
  ('linked-uncredentialed','d','in-queue',1,'','','','generated','',0,0),
  ('fixer-main-unrelated','f','in-queue',1,'','','','generated','trunk-fixer',0,1)`); err != nil {
			return err
		}
		for _, id := range []string{"linked-repair", "linked-uncredentialed"} {
			if err := item.AddDerivedFromEdge(ctx, tx, id, "pilot-a"); err != nil {
				return err
			}
		}
		return nil
	})
	s.Close()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := drain.SetCutoff(ctx, path, "ms-pilot"); err != nil {
		t.Fatal(err)
	}
	call := func(args ...string) (int, string) {
		return runDispatchScopeFace(t, append([]string{"--root", root, "--store", path}, args...)...)
	}
	ok := func(args ...string) string {
		t.Helper()
		code, out := call(args...)
		if code != 0 {
			t.Fatalf("%v exit %d: %s", args, code, out)
		}
		return out
	}
	check := func(id string, allowed bool) {
		t.Helper()
		s, err := store.OpenRead(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err = s.ReadTx(ctx, func(r *store.Reader) error {
			reason, err := planner.HeldByDispatchScope(r, id)
			if err == nil && (reason == "") != allowed {
				t.Errorf("%s allowed=%v, want %v (hold %q)", id, reason == "", allowed, reason)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	ok("--only", "pilot-a", "--safety-repairs=false", "--deps=false", "--splits=false", "--followups=false")
	ordinary := ok("--status", "--json")
	check("fixer-main-unrelated", true)
	for _, ids := range []string{"", "unknown", "pilot-a,ordinary", "pilot-a,"} {
		if code, _ := call("--pilot", "ms-pilot", "--only", ids); code == 0 {
			t.Fatalf("accepted invalid root list %q", ids)
		}
	}
	active := ok("--pilot", "ms-pilot", "--only", "pilot-a,pilot-b", "--json")
	for _, want := range []string{`"active"`, `"ms-pilot"`, `"pilot-a"`, `"pilot-b"`, `"ordinary_scope"`} {
		if !strings.Contains(active, want) {
			t.Errorf("pilot status missing %s: %s", want, active)
		}
	}
	for _, id := range []string{"pilot-a", "pilot-b", "linked-repair"} {
		check(id, true)
	}
	for _, id := range []string{"ordinary", "express", "global-defect", "linked-uncredentialed", "fixer-main-unrelated"} {
		check(id, false)
	}
	ok("--pause-pilot")
	if status := ok("--status", "--json"); !strings.Contains(status, `"paused"`) {
		t.Errorf("paused state not persisted: %s", status)
	}
	check("pilot-a", false)
	if _, err := drain.ClearCutoff(ctx, path); err != nil {
		t.Fatal(err)
	}
	check("fixer-main-unrelated", false)
	ok("--leave-pilot")
	if restored := ok("--status", "--json"); restored != ordinary {
		t.Errorf("ordinary scope changed: before %s after %s", ordinary, restored)
	}
	check("fixer-main-unrelated", true)
}
