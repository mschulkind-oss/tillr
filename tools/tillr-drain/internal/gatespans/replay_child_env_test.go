package gatespans

import (
	"strings"
	"testing"
)

func TestReplayChildEnvOmitsRunID(t *testing.T) {
	t.Setenv("TILLR_RUN_ID", "run-inherited")
	cfg := ReplayConfig{RunID: "run-replay", ItemID: "item-x"}
	env := ReplayChildEnv(cfg, "TILLR_SPAN_ID=span-1")
	var gotItem, gotSpan bool
	for _, kv := range env {
		if strings.HasPrefix(kv, "TILLR_RUN_ID=") {
			t.Fatalf("ReplayChildEnv carried %q", kv)
		}
		gotItem = gotItem || kv == "TILLR_ITEM_ID=item-x"
		gotSpan = gotSpan || kv == "TILLR_SPAN_ID=span-1"
	}
	if !gotItem || !gotSpan {
		t.Fatalf("item/extra env missing: item=%v span=%v", gotItem, gotSpan)
	}
}

func TestReplayChildEnvEnsuresTrimpath(t *testing.T) {
	t.Setenv("GOFLAGS", "-mod=mod")
	t.Setenv("TILLR_GATE_TRIMPATH", "")
	cfg := ReplayConfig{RunID: "run-replay", ItemID: "item-x"}
	env := ReplayChildEnv(cfg)
	var gotGoFlags string
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "GOFLAGS="); ok {
			gotGoFlags = v
		}
	}
	if gotGoFlags != "-mod=mod -trimpath" {
		t.Fatalf("GOFLAGS = %q, want %q", gotGoFlags, "-mod=mod -trimpath")
	}

	t.Setenv("TILLR_GATE_TRIMPATH", "0")
	env = ReplayChildEnv(cfg)
	gotGoFlags = ""
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "GOFLAGS="); ok {
			gotGoFlags = v
		}
	}
	if gotGoFlags != "-mod=mod" {
		t.Fatalf("GOFLAGS = %q, want -mod=mod when opted out", gotGoFlags)
	}
}
