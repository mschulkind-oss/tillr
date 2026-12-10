package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

var (
	fakeVantageOnce    sync.Once
	fakeVantageBinData []byte
	fakeVantageErr     error
)

func compiledFakeVantageBinary() ([]byte, error) {
	fakeVantageOnce.Do(func() {
		srcDir, err := os.MkdirTemp("", "fake-vantage-src-*")
		if err != nil {
			fakeVantageErr = err
			return
		}
		defer os.RemoveAll(srcDir)
		src := `package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func main() {
	prog := filepath.Base(os.Args[0])
	if logPath := os.Getenv("FAKE_VANTAGE_LOG"); logPath != "" {
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err == nil {
			fmt.Fprintf(f, "%s %s\n", prog, strings.Join(os.Args[1:], " "))
			_ = f.Close()
		}
	}
	if prog == "uvx" {
		fmt.Println(os.Getenv("FAKE_VANTAGE_BIN"))
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Println("vantage-check 0.12.0")
		return
	}
	if out := os.Getenv("FAKE_VANTAGE_REPORT"); out != "" {
		fmt.Print(out)
		return
	}
	fmt.Print(` + "`" + `{"version":"0.12.0","findings":[]}` + "`" + `)
}
`
		if err := os.WriteFile(filepath.Join(srcDir, "main.go"), []byte(src), 0o644); err != nil {
			fakeVantageErr = err
			return
		}
		outBin := filepath.Join(srcDir, "fake-vantage")
		cmd := exec.Command("go", "build", "-o", outBin, filepath.Join(srcDir, "main.go"))
		if out, err := cmd.CombinedOutput(); err != nil {
			fakeVantageErr = err
			_ = out
			return
		}
		fakeVantageBinData, fakeVantageErr = os.ReadFile(outBin)
	})
	return fakeVantageBinData, fakeVantageErr
}

func TestVantageCacheFreshOutlivesAnHour(t *testing.T) {
	now := int64(1_000_000)
	if !vantageCacheFresh(now-2*3600, now) {
		t.Fatal("a record two hours old should still be fresh; validation is by mtime")
	}
	if vantageCacheFresh(now-vantageCacheTTL, now) {
		t.Fatal("a record at the TTL should be stale")
	}
}

func buildFakeVantageTools(t *testing.T, dir string) (binDir, resolvedDir, logFile string) {
	t.Helper()
	binDir = filepath.Join(dir, "pathbin")
	resolvedDir = filepath.Join(dir, "resolved")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(resolvedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	logFile = filepath.Join(dir, "invocations.log")
	raw, err := compiledFakeVantageBinary()
	if err != nil {
		t.Fatalf("build fake tool: %v", err)
	}
	uvxBin := filepath.Join(binDir, "uvx")
	if err := os.WriteFile(uvxBin, raw, 0o755); err != nil {
		t.Fatal(err)
	}
	vantageBin := filepath.Join(resolvedDir, "vantage-check")
	if err := os.WriteFile(vantageBin, raw, 0o755); err != nil {
		t.Fatal(err)
	}
	return binDir, resolvedDir, logFile
}

func TestResolveVantageCommandOptsDefersCacheWriteAndSkipsVersionSubprocess(t *testing.T) {
	dir := t.TempDir()
	binDir, resolvedDir, logFile := buildFakeVantageTools(t, dir)
	vantageBin := filepath.Join(resolvedDir, "vantage-check")
	cacheHome := filepath.Join(dir, "xdg-cache")
	uvCache := filepath.Join(dir, "uv-cache")
	docDir := filepath.Join(dir, "repo")
	if err := os.MkdirAll(docDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(docDir, "README.md"), []byte("# Hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PATH", binDir)
	t.Setenv("RENDER_VERSION", "")
	t.Setenv("XDG_CACHE_HOME", cacheHome)
	t.Setenv("HOME", dir)
	t.Setenv("UV_CACHE_DIR", uvCache)
	t.Setenv("FAKE_VANTAGE_LOG", logFile)
	t.Setenv("FAKE_VANTAGE_BIN", vantageBin)
	t.Setenv("FAKE_VANTAGE_REPORT", `{"version":"0.12.0","findings":[]}`)

	// Cold cache: needVersion=false skips `vantage-check version` and returns a writeCache callback.
	bin, prefix, version, writeCache := resolveVantageCommandOpts(false)
	if bin != vantageBin || len(prefix) != 0 || version != "" || writeCache == nil {
		t.Fatalf("resolveVantageCommandOpts(false) = (%q, %v, %q, %v); want (%q, nil, \"\", non-nil)", bin, prefix, version, writeCache != nil, vantageBin)
	}
	logBytes, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(logBytes), "vantage-check version") {
		t.Fatalf("resolveVantageCommandOpts(false) invoked version subprocess:\n%s", logBytes)
	}
	matches, _ := filepath.Glob(filepath.Join(cacheHome, "tillr", "repo-gate", "vantage-check-*.json"))
	if len(matches) != 0 {
		t.Fatalf("expected no cache file before renderDocuments, got %v", matches)
	}

	// renderDocuments populates the cache from report.Version without running `vantage-check version`.
	code, rep, _ := renderDocuments(docDir, []string{"README.md"}, nil, nil)
	if code != 0 || rep == nil || rep.Version != "0.12.0" {
		t.Fatalf("renderDocuments = (code=%d, rep=%+v); want code=0 version=0.12.0", code, rep)
	}
	logBytes, err = os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(logBytes), "vantage-check version") {
		t.Fatalf("renderDocuments invoked version subprocess:\n%s", logBytes)
	}
	matches, _ = filepath.Glob(filepath.Join(cacheHome, "tillr", "repo-gate", "vantage-check-*.json"))
	if len(matches) != 1 {
		t.Fatalf("expected 1 cache file after renderDocuments, got %v", matches)
	}

	// Subsequent resolveVantageCommand hits the populated cache without spawning uvx or vantage-check.
	if err := os.Truncate(logFile, 0); err != nil {
		t.Fatal(err)
	}
	bin2, prefix2, version2 := resolveVantageCommand()
	if bin2 != vantageBin || len(prefix2) != 0 || version2 != "0.12.0" {
		t.Fatalf("warm resolveVantageCommand() = (%q, %v, %q); want (%q, nil, \"0.12.0\")", bin2, prefix2, version2, vantageBin)
	}
	logBytes, err = os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	if len(strings.TrimSpace(string(logBytes))) != 0 {
		t.Fatalf("warm resolveVantageCommand() should not spawn subprocesses, got:\n%s", logBytes)
	}
}

func TestRenderDocumentsDoesNotWriteCacheWithoutReportVersion(t *testing.T) {
	for _, tc := range []struct {
		name   string
		report string
	}{
		{name: "empty_version", report: `{"version":"","findings":[]}`},
		{name: "unreadable_report", report: `not-json`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			binDir, resolvedDir, logFile := buildFakeVantageTools(t, dir)
			vantageBin := filepath.Join(resolvedDir, "vantage-check")
			cacheHome := filepath.Join(dir, "xdg-cache")
			docDir := filepath.Join(dir, "repo")
			if err := os.MkdirAll(docDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(docDir, "README.md"), []byte("# Hello\n"), 0o644); err != nil {
				t.Fatal(err)
			}

			t.Setenv("PATH", binDir)
			t.Setenv("RENDER_VERSION", "")
			t.Setenv("XDG_CACHE_HOME", cacheHome)
			t.Setenv("HOME", dir)
			t.Setenv("UV_CACHE_DIR", filepath.Join(dir, "uv-cache"))
			t.Setenv("FAKE_VANTAGE_LOG", logFile)
			t.Setenv("FAKE_VANTAGE_BIN", vantageBin)
			t.Setenv("FAKE_VANTAGE_REPORT", tc.report)

			_, _, _ = renderDocuments(docDir, []string{"README.md"}, nil, nil)
			matches, _ := filepath.Glob(filepath.Join(cacheHome, "tillr", "repo-gate", "vantage-check-*.json"))
			if len(matches) != 0 {
				t.Fatalf("expected no cache file for %s, got %v", tc.name, matches)
			}
		})
	}
}

func TestTrackedChangesLargeWatchSet(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, false)
	var watched []string
	for i := range 12 {
		rel := filepath.ToSlash(filepath.Join("docs", "design", "doc-"+strconv.Itoa(i)+".md"))
		writeFixtureFile(t, f.repo, rel, "# Doc\n")
		watched = append(watched, rel)
	}
	writeFixtureFile(t, f.repo, "watched-dir/sub/file.go", "package sub\n")
	watched = append(watched, "watched-dir")
	writeFixtureFile(t, f.repo, "unrelated.txt", "clean\n")
	f.commit()

	// Modify one watched file, one file under a watched directory, and one unwatched file on disk.
	writeFixtureFile(t, f.repo, watched[3], "# Modified\n")
	writeFixtureFile(t, f.repo, "watched-dir/sub/file.go", "package sub // dirty\n")
	writeFixtureFile(t, f.repo, "unrelated.txt", "dirty\n")

	changed, err := trackedChanges(f.repo, watched)
	if err != nil {
		t.Fatalf("trackedChanges: %v", err)
	}
	if len(changed) != 2 || !changed[watched[3]] || !changed["watched-dir/sub/file.go"] {
		t.Fatalf("trackedChanges = %v, want %s and watched-dir/sub/file.go", changed, watched[3])
	}
}

func TestPrepareRoadmapSectionsSplitsWithUnroutedConfig(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, false)
	writeFixtureFile(t, f.repo, ".vantage.toml", "[check.rules]\n\"planning/unrouted\" = \"error\"\n")
	f.roadmap("---\ntitle: \"Roadmap\"\n---\n\n# Roadmap\n\n## First\n\nOne.\n\n## Second\n\nTwo.\n")

	paths, locations, temporary, err := prepareRoadmapSections(f.repo, "HEAD", []string{roadmapPath}, map[string]string{}, map[string][]string{}, nil)
	defer cleanupRoadmapSections(temporary)
	if err != nil {
		t.Fatalf("prepareRoadmapSections: %v", err)
	}
	if len(paths) < 2 || len(locations) < 2 {
		t.Fatalf("expected roadmap to split into sections despite unrouted config, got paths=%v locations=%v", paths, locations)
	}
}

// A warm record survives a rewrite of uv's package index: another uvx run
// touches that file without changing the resolved renderer, and the old
// rule paid a cold uvx resolution for it.
func TestResolveVantageCommandWarmCacheSurvivesUVIndexTouch(t *testing.T) {
	dir := t.TempDir()
	binDir, resolvedDir, logFile := buildFakeVantageTools(t, dir)
	vantageBin := filepath.Join(resolvedDir, "vantage-check")
	uvCache := filepath.Join(dir, "uv-cache")
	index := filepath.Join(uvCache, "simple-v28", "pypi", "vantage-check.rkyv")
	if err := os.MkdirAll(filepath.Dir(index), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(index, []byte("index"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	t.Setenv("RENDER_VERSION", "")
	t.Setenv("XDG_CACHE_HOME", filepath.Join(dir, "xdg-cache"))
	t.Setenv("HOME", dir)
	t.Setenv("UV_CACHE_DIR", uvCache)
	t.Setenv("FAKE_VANTAGE_LOG", logFile)
	t.Setenv("FAKE_VANTAGE_BIN", vantageBin)

	if bin, _, version := resolveVantageCommand(); bin != vantageBin || version != "0.12.0" {
		t.Fatalf("cold resolveVantageCommand() = (%q, %q); want (%q, 0.12.0)", bin, version, vantageBin)
	}
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(index, later, later); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(logFile, 0); err != nil {
		t.Fatal(err)
	}
	if bin, _, version := resolveVantageCommand(); bin != vantageBin || version != "0.12.0" {
		t.Fatalf("warm resolveVantageCommand() = (%q, %q); want (%q, 0.12.0)", bin, version, vantageBin)
	}
	logBytes, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	if len(strings.TrimSpace(string(logBytes))) != 0 {
		t.Fatalf("a touched uv index must not force a cold resolution, got:\n%s", logBytes)
	}
}
