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
}
