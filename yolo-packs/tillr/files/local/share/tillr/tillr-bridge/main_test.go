package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-bridge/conformance"
	"github.com/mschulkind-oss/tillr-bridge/contract"
	"github.com/mschulkind-oss/tillr-bridge/fakeadapter"
)

func TestMain(m *testing.M) {
	if os.Getenv("TILLR_BRIDGE_TEST_FAKE_ADAPTER") == "1" {
		fa, err := fakeadapter.NewFileBacked(os.Getenv("TILLR_FAKE_ADAPTER_STATE"))
		if err != nil {
			os.Exit(contract.ExitInternal)
		}
		os.Exit(fa.RunCLI(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

func TestHelpVersionAndUsage(t *testing.T) {
	var out, errBuf bytes.Buffer
	if code := run([]string{"--help"}, &out, &errBuf, os.LookupEnv); code != contract.ExitOK {
		t.Fatalf("--help code=%d, want 0", code)
	}
	if !strings.Contains(out.String(), "doctor") || !strings.Contains(out.String(), "test-adapter") || !strings.Contains(out.String(), "sync") || !strings.Contains(out.String(), "watch") {
		t.Fatalf("unexpected --help output: %q", out.String())
	}

	out.Reset()
	if code := run([]string{"--version"}, &out, &errBuf, os.LookupEnv); code != contract.ExitOK {
		t.Fatalf("--version code=%d, want 0", code)
	}
	if strings.TrimSpace(out.String()) == "" {
		t.Fatal("--version printed empty output")
	}

	if code := run([]string{"unknown-cmd"}, &out, &errBuf, os.LookupEnv); code != contract.ExitUsage {
		t.Fatalf("unknown-cmd code=%d, want %d", code, contract.ExitUsage)
	}
}

func TestDoctorNoBridgesConfigured(t *testing.T) {
	repo := t.TempDir()
	var out, errBuf bytes.Buffer
	code := run([]string{"doctor", "--repo", repo}, &out, &errBuf, os.LookupEnv)
	if code != contract.ExitOK {
		t.Fatalf("doctor empty repo code=%d stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "inert") {
		t.Fatalf("expected inert message, got %q", out.String())
	}
}

func TestDoctorWithConfiguredFakeAdapterAndJSON(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	binDir := filepath.Join(repo, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(binDir, "fake-adapter")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nexec \""+exe+"\" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	toml := `
[[tickets.bridge]]
name = "fake"
adapter = ["./bin/fake-adapter"]
mode = "bidirectional"
actor = "project:tillr/agent"
env_refs = ["TILLR_BRIDGE_TEST_FAKE_ADAPTER", "TILLR_FAKE_ADAPTER_STATE"]
`
	if err := os.WriteFile(filepath.Join(repo, ".tillr.toml"), []byte(toml), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TILLR_BRIDGE_TEST_FAKE_ADAPTER", "1")
	t.Setenv("TILLR_FAKE_ADAPTER_STATE", filepath.Join(t.TempDir(), "state.json"))

	var out, errBuf bytes.Buffer
	code := run([]string{"doctor", "--repo", repo, "--json"}, &out, &errBuf, os.LookupEnv)
	if code != contract.ExitOK {
		t.Fatalf("doctor code=%d stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}
	var rep doctorReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("decode doctor json: %v", err)
	}
	if !rep.Healthy || len(rep.Bridges) != 1 || rep.Bridges[0].Capabilities == nil || rep.Bridges[0].Capabilities.AdapterName != "fake" {
		t.Fatalf("unexpected doctor report: %+v", rep)
	}
}

func TestDoctorMissingAdapterFailsWithExitExternal(t *testing.T) {
	repo := t.TempDir()
	toml := `
[[tickets.bridge]]
name = "missing"
adapter = ["./no-such-adapter"]
`
	if err := os.WriteFile(filepath.Join(repo, ".tillr.toml"), []byte(toml), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	code := run([]string{"doctor", "--repo", repo}, &out, &errBuf, os.LookupEnv)
	if code != contract.ExitExternal {
		t.Fatalf("doctor missing adapter code=%d, want %d", code, contract.ExitExternal)
	}
}

func TestTestAdapterCLIJSONAndFailures(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TILLR_BRIDGE_TEST_FAKE_ADAPTER", "1")
	t.Setenv("TILLR_FAKE_ADAPTER_STATE", filepath.Join(t.TempDir(), "state.json"))

	var out, errBuf bytes.Buffer
	code := run([]string{
		"test-adapter",
		"--adapter", exe,
		"--env-ref", "TILLR_BRIDGE_TEST_FAKE_ADAPTER",
		"--env-ref", "TILLR_FAKE_ADAPTER_STATE",
		"--expired-cursor", "expired",
		"--json",
	}, &out, &errBuf, os.LookupEnv)
	if code != contract.ExitOK {
		t.Fatalf("test-adapter code=%d stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}
	var rep conformance.Report
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("decode conformance json: %v", err)
	}
	if !rep.Passed || rep.AdapterName != "fake" {
		t.Fatalf("unexpected conformance report: %+v", rep)
	}

	// Missing --adapter -> ExitUsage (2).
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"test-adapter"}, &out, &errBuf, os.LookupEnv); code != contract.ExitUsage {
		t.Fatalf("test-adapter without --adapter code=%d, want %d", code, contract.ExitUsage)
	}

	// Failing adapter -> ExitNegative (1).
	out.Reset()
	errBuf.Reset()
	code = run([]string{
		"test-adapter",
		"--adapter", exe,
		"--env-ref", "TILLR_BRIDGE_TEST_FAKE_ADAPTER",
		"--env-ref", "TILLR_FAKE_ADAPTER_STATE",
		"--config", `{"force_exit_code": 4}`,
	}, &out, &errBuf, os.LookupEnv)
	if code != contract.ExitNegative {
		t.Fatalf("failing test-adapter code=%d, want %d", code, contract.ExitNegative)
	}
}

func TestSyncAndWatchCLIWithFakeAdapter(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	binDir := filepath.Join(repo, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(binDir, "fake-adapter")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nexec \""+exe+"\" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	toml := `
[intake]
dir = "docs/intake"
paths = ["docs/"]

[[tickets.bridge]]
name = "fake"
adapter = ["./bin/fake-adapter"]
mode = "bidirectional"
actor = "project:tillr/agent"
env_refs = ["TILLR_BRIDGE_TEST_FAKE_ADAPTER", "TILLR_FAKE_ADAPTER_STATE"]
`
	if err := os.WriteFile(filepath.Join(repo, ".tillr.toml"), []byte(toml), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, ".tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(repo, ".tillr", "store.db")
	t.Setenv("TILLR_BRIDGE_TEST_FAKE_ADAPTER", "1")
	t.Setenv("TILLR_FAKE_ADAPTER_STATE", filepath.Join(t.TempDir(), "state.json"))

	// First sync creates FAKE-1.
	var out, errBuf bytes.Buffer
	code := run([]string{"sync", "--repo", repo, "--store", storePath, "--json"}, &out, &errBuf, os.LookupEnv)
	if code != contract.ExitOK {
		t.Fatalf("sync code=%d stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}
	var rep syncReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("decode sync json: %v", err)
	}
	if len(rep.Results) != 1 || rep.Results[0].ItemsCreated != 1 || rep.Results[0].Cursor != "1:1" {
		t.Fatalf("unexpected sync report: %+v", rep)
	}

	// Second sync deduplicates FAKE-1.
	out.Reset()
	errBuf.Reset()
	code = run([]string{"sync", "--repo", repo, "--store", storePath, "--json"}, &out, &errBuf, os.LookupEnv)
	if code != contract.ExitOK {
		t.Fatalf("second sync code=%d stderr=%s", code, errBuf.String())
	}
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("decode second sync json: %v", err)
	}
	if len(rep.Results) != 1 || rep.Results[0].ItemsCreated != 0 || rep.Results[0].Deduplicated != 1 {
		t.Fatalf("unexpected second sync report: %+v", rep)
	}

	// Unknown bridge name -> ExitUsage.
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"watch", "--repo", repo, "--bridge", "no-such"}, &out, &errBuf, os.LookupEnv); code != contract.ExitUsage {
		t.Fatalf("watch unknown bridge code=%d, want %d", code, contract.ExitUsage)
	}
}
