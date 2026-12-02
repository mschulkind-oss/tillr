package shards

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func floatPtr(v float64) *float64 { return &v }

func TestBuildCheckProfilePauseContAndSubtests(t *testing.T) {
	t.Parallel()
	batches := []ShardEventBatch{
		{
			ShardIndex: 0,
			Cached:     false,
			Events: []TestEvent{
				{Action: goTestActionRun, Package: "example.com/pkg", Test: "TestSerial"},
				{Action: goTestActionPass, Package: "example.com/pkg", Test: "TestSerial", Elapsed: floatPtr(0.05)},
				{Action: goTestActionRun, Package: "example.com/pkg", Test: "TestPar"},
				{Action: goTestActionPause, Package: "example.com/pkg", Test: "TestPar"},
				{Action: goTestActionCont, Package: "example.com/pkg", Test: "TestPar"},
				{Action: goTestActionRun, Package: "example.com/pkg", Test: "TestPar/sub"},
				{Action: goTestActionPause, Package: "example.com/pkg", Test: "TestPar/sub"},
				{Action: goTestActionCont, Package: "example.com/pkg", Test: "TestPar/sub"},
				{Action: goTestActionPass, Package: "example.com/pkg", Test: "TestPar/sub", Elapsed: floatPtr(0.12)},
				{Action: goTestActionPass, Package: "example.com/pkg", Test: "TestPar", Elapsed: floatPtr(0.20)},
			},
		},
	}

	prof := BuildCheckProfile(batches, BuildsProfile{
		GoBuildInvocations: 1,
		CachedPackages:     0,
		UncachedPackages:   1,
	}, 1)

	if prof.Parallelism.TotalTests != 3 {
		t.Fatalf("TotalTests = %d, want 3", prof.Parallelism.TotalTests)
	}
	if prof.Parallelism.ParallelTests != 2 {
		t.Fatalf("ParallelTests = %d, want 2", prof.Parallelism.ParallelTests)
	}
	if prof.Parallelism.SerialTests != 1 {
		t.Fatalf("SerialTests = %d, want 1", prof.Parallelism.SerialTests)
	}
	if prof.Parallelism.PauseEventsSeen != 2 {
		t.Fatalf("PauseEventsSeen = %d, want 2", prof.Parallelism.PauseEventsSeen)
	}
	if prof.Parallelism.RunnerParallelLimit != 1 {
		t.Fatalf("RunnerParallelLimit = %d, want 1", prof.Parallelism.RunnerParallelLimit)
	}
	if len(prof.TopTests) != 3 {
		t.Fatalf("len(TopTests) = %d, want 3", len(prof.TopTests))
	}
	if prof.TopTests[0].Test != "TestPar" || prof.TopTests[0].ElapsedMS != 200 || !prof.TopTests[0].Parallel {
		t.Fatalf("TopTests[0] = %+v", prof.TopTests[0])
	}
	if prof.TopTests[1].Test != "TestPar/sub" || prof.TopTests[1].ElapsedMS != 120 || !prof.TopTests[1].Parallel {
		t.Fatalf("TopTests[1] = %+v", prof.TopTests[1])
	}
	if prof.TopTests[2].Test != "TestSerial" || prof.TopTests[2].ElapsedMS != 50 || prof.TopTests[2].Parallel {
		t.Fatalf("TopTests[2] = %+v", prof.TopTests[2])
	}
	if prof.Builds.TestSubprocessBuilds == nil {
		t.Fatal("expected non-nil TestSubprocessBuilds")
	}
}

func TestStrippedOuterEnvIncludesProfileEnv(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"TILLR_GATE_PROFILE_OUT", "TILLR_GATE_CHECK_PROFILE_OUT"} {
		if !slices.Contains(StrippedOuterEnv, key) {
			t.Fatalf("StrippedOuterEnv missing %q", key)
		}
	}
}

func TestRunCLISubtestsExcludedFromDurationsIncludedInProfile(t *testing.T) {
	tmp := t.TempDir()
	modDir := filepath.Join(tmp, "mod")
	if err := os.MkdirAll(modDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modDir, "go.mod"), []byte("module example.com/subtestmod\n\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	testSrc := `package subtestmod

import "testing"

func TestParent(t *testing.T) {
	t.Parallel()
	t.Run("sub", func(t *testing.T) {
		t.Parallel()
	})
}
`
	if err := os.WriteFile(filepath.Join(modDir, "sample_test.go"), []byte(testSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	durationsPath := filepath.Join(tmp, "durations.json")
	if err := os.WriteFile(durationsPath, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	profilePath := filepath.Join(tmp, "check-profile.json")
	scratchDir := filepath.Join(tmp, "scratch")
	if err := os.MkdirAll(scratchDir, 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv(ProfileOutEnv, profilePath)
	t.Setenv("TMPDIR", scratchDir)

	code := RunCLI([]string{
		"-k", "1",
		"--durations", durationsPath,
		"--record", durationsPath,
		"--scratch", scratchDir,
		modDir,
	})
	if code != 0 {
		t.Fatalf("RunCLI exited %d, want 0", code)
	}

	durRaw, err := os.ReadFile(durationsPath)
	if err != nil {
		t.Fatal(err)
	}
	var durMap map[string]map[string]float64
	if err := json.Unmarshal(durRaw, &durMap); err != nil {
		t.Fatal(err)
	}
	pkgDurs := durMap["example.com/subtestmod"]
	if _, ok := pkgDurs["TestParent"]; !ok {
		t.Fatalf("expected TestParent in durations.json, got %+v", pkgDurs)
	}
	for name := range pkgDurs {
		if strings.Contains(name, "/") {
			t.Fatalf("unexpected subtest %q in durations.json", name)
		}
	}

	profRaw, err := os.ReadFile(profilePath)
	if err != nil {
		t.Fatal(err)
	}
	var prof CheckProfile
	if err := json.Unmarshal(profRaw, &prof); err != nil {
		t.Fatal(err)
	}
	if prof.Parallelism.PauseEventsSeen < 2 {
		t.Fatalf("PauseEventsSeen = %d, want >= 2", prof.Parallelism.PauseEventsSeen)
	}
	var sawSub bool
	for _, entry := range prof.TopTests {
		if entry.Test == "TestParent/sub" {
			sawSub = true
			if !entry.Parallel {
				t.Fatalf("expected TestParent/sub Parallel=true, got %+v", entry)
			}
		}
	}
	if !sawSub {
		t.Fatalf("expected TestParent/sub in TopTests, got %+v", prof.TopTests)
	}
	if prof.Builds.GoBuildInvocations != 1 || prof.Builds.UncachedPackages != 1 {
		t.Fatalf("unexpected Builds: %+v", prof.Builds)
	}
}
