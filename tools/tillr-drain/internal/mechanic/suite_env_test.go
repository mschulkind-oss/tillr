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
