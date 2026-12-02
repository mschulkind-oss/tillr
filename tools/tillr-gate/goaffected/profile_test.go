package goaffected

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-gate/internal/profile"
)

func TestParseGoTestJSONPauseContAndSubtests(t *testing.T) {
	t.Parallel()
	stream := strings.Join([]string{
		`{"Action":"run","Package":"example.com/p","Test":"TestA"}`,
		`{"Action":"pause","Package":"example.com/p","Test":"TestA"}`,
		`{"Action":"cont","Package":"example.com/p","Test":"TestA"}`,
		`{"Action":"run","Package":"example.com/p","Test":"TestA/sub"}`,
		`{"Action":"pause","Package":"example.com/p","Test":"TestA/sub"}`,
		`{"Action":"cont","Package":"example.com/p","Test":"TestA/sub"}`,
		`{"Action":"pass","Package":"example.com/p","Test":"TestA/sub","Elapsed":0.04}`,
		`{"Action":"pass","Package":"example.com/p","Test":"TestA","Elapsed":0.09}`,
		`{"Action":"run","Package":"example.com/p","Test":"TestB"}`,
		`{"Action":"pass","Package":"example.com/p","Test":"TestB","Elapsed":0.02}`,
		`{"Action":"output","Package":"example.com/p","Output":"ok  \texample.com/p\t0.110s\n"}`,
		`{"Action":"pass","Package":"example.com/p","Elapsed":0.11}`,
	}, "\n") + "\n"

	parsed, _ := ParseGoTestJSON(stream)
	rec, ok := parsed["example.com/p"]
	if !ok {
		t.Fatalf("missing package in parsed: %+v", parsed)
	}
	if rec.PauseEventsSeen != 2 {
		t.Fatalf("PauseEventsSeen = %d, want 2", rec.PauseEventsSeen)
	}
	if len(rec.Tests) != 3 {
		t.Fatalf("len(Tests) = %d, want 3: %+v", len(rec.Tests), rec.Tests)
	}
	byName := make(map[string]profile.TestProfileEntry, len(rec.Tests))
	for _, entry := range rec.Tests {
		byName[entry.Test] = entry
	}
	if !byName["TestA"].Parallel || byName["TestA"].ElapsedMS != 90 {
		t.Fatalf("TestA = %+v", byName["TestA"])
	}
	if !byName["TestA/sub"].Parallel || byName["TestA/sub"].ElapsedMS != 40 {
		t.Fatalf("TestA/sub = %+v", byName["TestA/sub"])
	}
	if byName["TestB"].Parallel || byName["TestB"].ElapsedMS != 20 {
		t.Fatalf("TestB = %+v", byName["TestB"])
	}
}

func TestStrippedOuterEnvIncludesProfileEnv(t *testing.T) {
	t.Parallel()
	stripped := StrippedOuterEnv()
	for _, key := range []string{"TILLR_GATE_PROFILE_OUT", "TILLR_GATE_CHECK_PROFILE_OUT"} {
		if !slices.Contains(stripped, key) {
			t.Fatalf("StrippedOuterEnv missing %q", key)
		}
	}
}

func TestWriteProfileAtomicNonFatal(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	blocker := filepath.Join(tmp, "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Writing under a file path must not panic.
	WriteProfileAtomic(filepath.Join(blocker, "profile.json"), profile.CheckProfile{
		TopTests: []profile.TestProfileEntry{},
		Builds:   profile.BuildsProfile{TestSubprocessBuilds: []profile.TestSubprocessBuild{}},
	})
}
