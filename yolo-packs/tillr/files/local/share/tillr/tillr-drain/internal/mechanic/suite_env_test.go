package mechanic

import (
	"strings"
	"testing"
)

func TestSuiteSubprocessEnvEnsuresTrimpath(t *testing.T) {
	env := suiteSubprocessEnv([]string{"PATH=/usr/bin", "GOFLAGS=-mod=mod"}, "/tmp/scratch")
	var gotGoFlags string
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "GOFLAGS="); ok {
			gotGoFlags = v
		}
	}
	if gotGoFlags != "-mod=mod -trimpath" {
		t.Fatalf("GOFLAGS = %q, want %q", gotGoFlags, "-mod=mod -trimpath")
	}

	optedOut := suiteSubprocessEnv([]string{"PATH=/usr/bin", "GOFLAGS=-mod=mod", "TILLR_GATE_TRIMPATH=0"}, "/tmp/scratch")
	gotGoFlags = ""
	for _, kv := range optedOut {
		if v, ok := strings.CutPrefix(kv, "GOFLAGS="); ok {
			gotGoFlags = v
		}
	}
	if gotGoFlags != "-mod=mod" {
		t.Fatalf("GOFLAGS = %q, want -mod=mod when opted out", gotGoFlags)
	}
}

func TestSuiteSubprocessEnvScrubsSensitiveKeys(t *testing.T) {
	env := suiteSubprocessEnv([]string{
		"PATH=/usr/bin",
		"BASH_ENV=/tmp/hook",
		"TILLR_SHIM_BIN=/tmp/shim",
		"TILLR_ITEM_ID=item-1",
		"TILLR_LANE_ID=lane-1",
		"TILLR_RUN_ID=run-1",
		"TILLR_SQLITE_TRACE=/tmp/trace",
		"BOARD_DRAIN_RUN=drain-1",
		"KEEP_ME=yes",
	}, "/tmp/scratch")
	got := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		got[k] = v
	}
	for _, k := range []string{"BASH_ENV", "TILLR_SHIM_BIN", "TILLR_ITEM_ID", "TILLR_LANE_ID", "TILLR_RUN_ID", "TILLR_SQLITE_TRACE", "BOARD_DRAIN_RUN"} {
		if _, ok := got[k]; ok {
			t.Errorf("%s leaked into suite env", k)
		}
	}
	if got["KEEP_ME"] != "yes" {
		t.Errorf("KEEP_ME = %q, want yes", got["KEEP_ME"])
	}
	if got["GOMAXPROCS"] != "1" || got["TMPDIR"] != "/tmp/scratch" {
		t.Errorf("GOMAXPROCS=%q TMPDIR=%q, want 1 and /tmp/scratch", got["GOMAXPROCS"], got["TMPDIR"])
	}
}
