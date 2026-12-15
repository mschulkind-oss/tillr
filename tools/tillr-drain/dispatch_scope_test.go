package main

import (
	"encoding/json"
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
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
