package run

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestBackendProbeCommand(t *testing.T) {
	t.Parallel()

	b := Backend{
		Adapter:        "/bin/echo",
		Model:          "primary-model",
		Models:         []string{"primary-model", "alt-model"},
		Effort:         "high",
		Account:        "subscription",
		CacheRetention: "short",
		TimeoutSeconds: 1800,
		HarnessArgs:    []string{"--settings", "/tmp/s.json"},
	}
	got, err := b.ProbeCommand("claude", "alt-model")
	if err != nil {
		t.Fatalf("ProbeCommand: %v", err)
	}
	want := []string{
		"/bin/echo", "--probe", "--backend", "claude", "--model", "alt-model",
		"--effort", "high", "--account", "subscription", "--cache-retention", "short", "--timeout", "60",
		"--", "--settings", "/tmp/s.json",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ProbeCommand = %v, want %v", got, want)
	}

	override := Backend{
		Adapter: "/bin/echo",
		Model:   "primary-model",
		Probe:   []string{"/bin/true", "--custom"},
	}
	gotOverride, err := override.ProbeCommand("custom", "")
	if err != nil {
		t.Fatalf("ProbeCommand override: %v", err)
	}
	if !reflect.DeepEqual(gotOverride, []string{"/bin/true", "--custom"}) {
		t.Fatalf("ProbeCommand override = %v", gotOverride)
	}
}

func TestInputsDigestStabilityAndSensitivity(t *testing.T) {
	root := t.TempDir()
	adapter := filepath.Join(root, "backends", "pi", "run-pi")
	preflight := filepath.Join(root, "backends", "preflight.sh")
	if err := os.MkdirAll(filepath.Dir(adapter), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(preflight, []byte("# preflight v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(adapter, []byte("#!/bin/sh\necho v1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bin", "pi-forks.list"), []byte("earendil-works/pi patch/v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "yolo-packs", "matt"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "yolo-packs", "matt", "pack.json"), []byte(`{"name":"matt","version":"1"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	agentDir := filepath.Join(root, "agent")
	if err := os.MkdirAll(agentDir, 0o755); err != nil {
		t.Fatal(err)
	}
	authFile := filepath.Join(agentDir, "auth.json")
	if err := os.WriteFile(authFile, []byte(`{"api_key":"secret-1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PI_CODING_AGENT_DIR", agentDir)
	t.Setenv("ANTHROPIC_API_KEY", "secret-token-1")

	b := Backend{
		Adapter: adapter,
		Model:   "anthropic/claude-test",
		Effort:  "medium",
	}
	d1 := InputsDigest(root, "pi", b, "anthropic/claude-test")
	d2 := InputsDigest(root, "pi", b, "anthropic/claude-test")
	if d1 == "" || d1 != d2 {
		t.Fatalf("digest not stable: %q vs %q", d1, d2)
	}

	// Secret changes must NOT alter InputsDigest.
	t.Setenv("ANTHROPIC_API_KEY", "secret-token-2")
	if err := os.WriteFile(authFile, []byte(`{"api_key":"secret-2"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	dSecret := InputsDigest(root, "pi", b, "anthropic/claude-test")
	if dSecret != d1 {
		t.Fatalf("secret change altered InputsDigest: %q -> %q", d1, dSecret)
	}

	// Route change MUST alter InputsDigest.
	dRoute := InputsDigest(root, "pi", b, "anthropic/claude-other")
	if dRoute == d1 {
		t.Fatalf("route change did not alter InputsDigest")
	}

	// Adapter script change MUST alter InputsDigest.
	if err := os.WriteFile(adapter, []byte("#!/bin/sh\necho v2\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	dAdapter := InputsDigest(root, "pi", b, "anthropic/claude-test")
	if dAdapter == d1 {
		t.Fatalf("adapter change did not alter InputsDigest")
	}

	// Pi forks list change MUST alter InputsDigest.
	if err := os.WriteFile(filepath.Join(root, "bin", "pi-forks.list"), []byte("earendil-works/pi patch/v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dForks := InputsDigest(root, "pi", b, "anthropic/claude-test")
	if dForks == dAdapter {
		t.Fatalf("pi-forks.list change did not alter InputsDigest")
	}

	// Native binary change MUST alter InputsDigest.
	bin1 := filepath.Join(root, "tillr-run-1")
	bin2 := filepath.Join(root, "tillr-run-2")
	if err := os.WriteFile(bin1, []byte("native-v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin2, []byte("native-v2"), 0o755); err != nil {
		t.Fatal(err)
	}
	nb := Backend{Adapter: "native", Model: "native-model"}
	t.Setenv("TILLR_RUN_BIN", bin1)
	dn1 := InputsDigest(root, "native", nb, "native-model")
	t.Setenv("TILLR_RUN_BIN", bin2)
	dn2 := InputsDigest(root, "native", nb, "native-model")
	if dn1 == dn2 {
		t.Fatalf("native tillr-run binary change did not alter InputsDigest")
	}
}
