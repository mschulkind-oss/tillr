package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// htmlFixtureSpec is a minimal, valid canonical machine written into each test's
// own temp repository, so these tests never read the real checkout.
const htmlFixtureSpec = `machine alpha_queue
  package alpha
  rationale:
    Queue lifecycle for hermetic atlas tests.

state pending initial
state done terminal

event finish

from pending on finish -> done
    witness "done_count"
    actor   drain
    code    "finishFixture in tools/alpha/alpha.go"
`

// htmlFixtureRepo writes one canonical machine under a fresh temp repository.
func htmlFixtureRepo(t *testing.T, body string) string {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, "tools", "alpha", "alpha.sm")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func exportHTML(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(append([]string{"export", "--html"}, args...), &stdout, &stderr)
	return code, stderr.String()
}

func writeSentinel(t *testing.T, out string) {
	t.Helper()
	if err := os.WriteFile(out, []byte("SENTINEL-DO-NOT-REPLACE"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func requireSentinel(t *testing.T, out string) {
	t.Helper()
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "SENTINEL-DO-NOT-REPLACE" {
		t.Fatalf("rejected input replaced output: %q", got)
	}
}

func TestExportHTMLRejectedOverlayKeepsOutput(t *testing.T) {
	root := htmlFixtureRepo(t, htmlFixtureSpec)
	dir := t.TempDir()
	out := filepath.Join(dir, "atlas.html")
	writeSentinel(t, out)
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte(`{"version":1,"digest":"sha256:bad","captured_at":"2026-01-01T00:00:00Z"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	code, stderr := exportHTML(t, "--root", root, "--overlay", bad, "--out", out)
	if code == 0 {
		t.Fatal("expected overlay rejection")
	}
	if !strings.Contains(stderr, "overlay rejected") {
		t.Fatalf("expected overlay diagnostic, got %q", stderr)
	}
	requireSentinel(t, out)
}

func TestExportHTMLInvalidSpecKeepsOutput(t *testing.T) {
	root := htmlFixtureRepo(t, "machine alpha_queue\n  package alpha\nfrom nope on finish -> nowhere\n")
	out := filepath.Join(t.TempDir(), "atlas.html")
	writeSentinel(t, out)
	code, stderr := exportHTML(t, "--root", root, "--out", out)
	if code == 0 {
		t.Fatal("expected invalid spec rejection")
	}
	if stderr == "" {
		t.Fatal("expected a diagnostic for the invalid spec")
	}
	requireSentinel(t, out)
}

func TestExportHTMLDuplicateCanonicalMachineKeepsOutput(t *testing.T) {
	root := htmlFixtureRepo(t, htmlFixtureSpec)
	dup := filepath.Join(root, "tools", "beta", "beta.sm")
	if err := os.MkdirAll(filepath.Dir(dup), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dup, []byte(htmlFixtureSpec), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "atlas.html")
	writeSentinel(t, out)
	code, stderr := exportHTML(t, "--root", root, "--out", out)
	if code == 0 {
		t.Fatal("expected duplicate canonical machine rejection")
	}
	if !strings.Contains(stderr, "duplicate canonical machine") {
		t.Fatalf("expected duplicate diagnostic, got %q", stderr)
	}
	requireSentinel(t, out)
}

func TestExportHTMLIsDeterministicAndLocalModeWorks(t *testing.T) {
	root := htmlFixtureRepo(t, htmlFixtureSpec)
	dir := t.TempDir()
	a := filepath.Join(dir, "a.html")
	b := filepath.Join(dir, "b.html")
	if code, stderr := exportHTML(t, "--root", root, "--out", a); code != 0 {
		t.Fatalf("repository export failed: %s", stderr)
	}
	if code, stderr := exportHTML(t, "--root", root, "--out", b); code != 0 {
		t.Fatalf("repeat export failed: %s", stderr)
	}
	first, _ := os.ReadFile(a)
	second, _ := os.ReadFile(b)
	if !bytes.Equal(first, second) {
		t.Fatal("repeated repository export changed bytes")
	}
	local := filepath.Join(dir, "local.html")
	if code, stderr := exportHTML(t, filepath.Join(root, "tools", "alpha", "alpha.sm"), "--out", local); code != 0 {
		t.Fatalf("local export failed: %s", stderr)
	}
}

func TestExportHTMLCheckDoesNotRewrite(t *testing.T) {
	root := htmlFixtureRepo(t, htmlFixtureSpec)
	out := filepath.Join(t.TempDir(), "atlas.html")
	if code, stderr := exportHTML(t, "--root", root, "--out", out); code != 0 {
		t.Fatalf("export failed: %s", stderr)
	}
	if code, stderr := exportHTML(t, "--root", root, "--out", out, "--check"); code != 0 {
		t.Fatalf("check on fresh output failed: %s", stderr)
	}
	before, _ := os.ReadFile(out)
	drifted := append(append([]byte{}, before...), []byte("drift")...)
	if err := os.WriteFile(out, drifted, 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _ := exportHTML(t, "--root", root, "--out", out, "--check"); code == 0 {
		t.Fatal("expected drift detection")
	}
	after, _ := os.ReadFile(out)
	if !bytes.Equal(after, drifted) {
		t.Fatal("--check rewrote the output")
	}
}

func TestExportHTMLRequiresOut(t *testing.T) {
	root := htmlFixtureRepo(t, htmlFixtureSpec)
	if code, _ := exportHTML(t, "--root", root); code != 2 {
		t.Fatalf("expected usage exit 2, got %d", code)
	}
}
