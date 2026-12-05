package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/record"
)

func TestRefusesWithoutAttendedLiveCaptureFlag(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	code := run([]string{"--backend", "pi"}, &stdout, &stderr)
	if code != record.ExitUsage {
		t.Fatalf("exit code = %d, want %d (ExitUsage)", code, record.ExitUsage)
	}
	if !strings.Contains(stderr.String(), "--attended-live-capture") {
		t.Fatalf("stderr = %q, want mention of --attended-live-capture", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("unexpected stdout: %q", stdout.String())
	}
}

func TestRefusesUnknownBackend(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	code := run([]string{"--attended-live-capture", "--backend", "bogus"}, &stdout, &stderr)
	if code != record.ExitUsage {
		t.Fatalf("exit code = %d, want %d", code, record.ExitUsage)
	}
	if !strings.Contains(stderr.String(), "bogus") {
		t.Fatalf("stderr = %q, want mention of bogus", stderr.String())
	}
}

func TestScrubFixture(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"cwd":"/tmp/capture-work-123","home":"/home/alice","user":"alice","host":"devbox.internal","auth":"Bearer secret-jwt-token-xyz","api":"x-api-key: my-secret-header-key","key":"sk-ant-api03-abcdef1234567890","gh":"ghp_1234567890abcdef","aws":"AKIA1234567890ABCDEF","env":"AWS_SECRET_ACCESS_KEY=supersecretval","sid1":"550e8400-e29b-41d4-a716-446655440000","sid2":"550e8400-e29b-41d4-a716-446655440000","sid3":"6ba7b810-9dad-11d1-80b4-00c04fd430c8"}`)

	got := string(scrubFixture(raw, ScrubOptions{
		WorkDir:  "/tmp/capture-work-123",
		HomeDir:  "/home/alice",
		TempDir:  "/tmp",
		Username: "alice",
		Hostname: "devbox.internal",
	}))

	for _, forbidden := range []string{
		"/tmp/capture-work-123",
		"alice",
		"devbox.internal",
		"secret-jwt-token-xyz",
		"my-secret-header-key",
		"sk-ant-api03-abcdef1234567890",
		"ghp_1234567890abcdef",
		"AKIA1234567890ABCDEF",
		"supersecretval",
		"550e8400-e29b-41d4-a716-446655440000",
		"6ba7b810-9dad-11d1-80b4-00c04fd430c8",
	} {
		if strings.Contains(got, forbidden) {
			t.Errorf("scrubbed output still contains %q:\n%s", forbidden, got)
		}
	}

	for _, want := range []string{
		"/fixture/worktree",
		"fixture-user",
		"fixture-host",
		"<REDACTED_TOKEN>",
		"00000000-0000-4000-8000-000000000001",
		"00000000-0000-4000-8000-000000000002",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("scrubbed output missing %q:\n%s", want, got)
		}
	}

	// Same UUID must map consistently.
	if strings.Count(got, "00000000-0000-4000-8000-000000000001") != 2 {
		t.Errorf("expected deterministic UUID reuse for sid1/sid2:\n%s", got)
	}
}

func TestWriteManifestEntry(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	manifestPath := filepath.Join(dir, "manifest.json")

	e1 := ManifestEntry{
		FixtureFile:    "captured-done.jsonl",
		Backend:        "pi",
		HarnessVersion: "pi 1.0.0",
		CapturedAt:     "2026-12-05T10:00:00Z",
		OutcomeClass:   "done",
		SHA256:         "abc123",
	}
	if err := writeManifestEntry(manifestPath, e1); err != nil {
		t.Fatalf("writeManifestEntry(1): %v", err)
	}

	e2 := e1
	e2.SHA256 = "def456"
	if err := writeManifestEntry(manifestPath, e2); err != nil {
		t.Fatalf("writeManifestEntry(2): %v", err)
	}

	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var entries []ManifestEntry
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].SHA256 != "def456" {
		t.Fatalf("manifest entries = %+v, want 1 entry with sha256=def456", entries)
	}
}
