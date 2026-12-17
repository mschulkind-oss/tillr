package setupcheck

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/buildstamp"
)

func extractedSupportDir(cacheHome string) string {
	return filepath.Join(cacheHome, "tillr", "support", strings.TrimPrefix(buildstamp.SupportRevision(), "sha256:"))
}

func TestResolveInstallRootSelfExtractsOverStaleShare(t *testing.T) {
	isolateUserInstallRoot(t)
	xdg := t.TempDir()
	t.Setenv("XDG_DATA_HOME", xdg)
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	stale := filepath.Join(xdg, "tillr")
	writeFile(t, filepath.Join(stale, "tillr", "buildstamp", "support-revision"), "sha256:stale\n")
	writeFile(t, filepath.Join(stale, "tillr-run", "backends", "pi", "run-pi"), "old")

	got, err := ResolveInstallRootFrom("", "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if want := extractedSupportDir(cache); got != want {
		t.Fatalf("got %s want %s", got, want)
	}
	rev, _, err := ReadInstallSupportRevision(got)
	if err != nil {
		t.Fatal(err)
	}
	if rev != buildstamp.SupportRevision() {
		t.Fatalf("extracted support-revision %q, want %q", rev, buildstamp.SupportRevision())
	}
	for _, rel := range []string{
		"tillr-run/backends/pi/run-pi",
		"tillr-run/backends/claude/run-claude",
		"tillr-run/backends/agy/run-agy",
		"tillr-trace/bash-shim.sh",
	} {
		info, err := os.Stat(filepath.Join(got, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("%s: %v", rel, err)
		}
		if info.Mode().Perm()&0o111 == 0 {
			t.Fatalf("%s extracted without an executable bit: %v", rel, info.Mode())
		}
	}
	if _, err := os.Stat(filepath.Join(got, "workflows")); err != nil {
		t.Fatalf("workflows not extracted: %v", err)
	}
}

func TestResolveInstallRootReusesExtractedSupportDir(t *testing.T) {
	isolateUserInstallRoot(t)
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)

	first, err := ResolveInstallRootFrom("", "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(first, "tillr-run", "sentinel")
	writeFile(t, sentinel, "kept")

	second, err := ResolveInstallRootFrom("", "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if second != first {
		t.Fatalf("second resolve %s, want %s", second, first)
	}
	if _, err := os.Stat(sentinel); err != nil {
		t.Fatalf("cache dir was re-extracted: %v", err)
	}
}

func TestResolveInstallRootKeepsMatchingShare(t *testing.T) {
	isolateUserInstallRoot(t)
	xdg := t.TempDir()
	t.Setenv("XDG_DATA_HOME", xdg)
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	share := filepath.Join(xdg, "tillr")
	writeFile(t, filepath.Join(share, "tillr", "buildstamp", "support-revision"), buildstamp.SupportRevision()+"\n")
	writeFile(t, filepath.Join(share, "tillr-run", "backends", "pi", "run-pi"), "x")

	got, err := ResolveInstallRootFrom("", "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if got != share {
		t.Fatalf("got %s want matching share %s", got, share)
	}
	if _, err := os.Stat(extractedSupportDir(cache)); !os.IsNotExist(err) {
		t.Fatalf("matching share must not extract support files: %v", err)
	}
}

func TestResolveInstallRootExplicitRootIsNotReplaced(t *testing.T) {
	envRoot := t.TempDir()
	got, err := ResolveInstallRootFrom(envRoot, "", t.TempDir())
	if err != nil || got != envRoot {
		t.Fatalf("got %q, %v; want explicit %q", got, err, envRoot)
	}
}
