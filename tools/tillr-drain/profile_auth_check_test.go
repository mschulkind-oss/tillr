package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/drain"
)

func TestCheckProfileAuth(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PI_CODING_AGENT_DIR", "")
	t.Setenv("COPILOT_GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")

	pol := &drain.Policy{
		Profile: "gemini",
		Backends: map[string]drain.Backend{
			"pi": {Adapter: "/usr/local/bin/run-pi", Model: "github-copilot/gemini-2.5-pro"},
		},
	}
	err := checkProfileAuth(pol)
	if err == nil || !strings.Contains(err.Error(), "github-copilot") {
		t.Fatalf("checkProfileAuth with missing copilot auth = %v, want github-copilot error", err)
	}

	piDir := filepath.Join(home, ".pi", "agent")
	if err := os.MkdirAll(piDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(piDir, "auth.json"), []byte(`{"github-copilot":{"access":"tok"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkProfileAuth(pol); err != nil {
		t.Fatalf("checkProfileAuth with auth.json = %v, want nil", err)
	}
}
