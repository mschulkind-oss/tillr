package shards

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

const emptyDisabledList = `{"version":1,"disabled":[]}`

func readDisabledFailures(t *testing.T, path string) []DisabledFailure {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []DisabledFailure
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func selectors(fs []DisabledFailure) []string {
	var out []string
	for _, f := range fs {
		out = append(out, f.Selector)
	}
	sort.Strings(out)
	return out
}

func TestTheProofDisablesEachFailedLeafTestAndTheRestDecidesTheRun(t *testing.T) {
	for _, mode := range []string{"uncached", "cached"} {
		t.Run(mode, func(t *testing.T) {
			root, mod, dur := writeDisabledFixture(t, emptyDisabledList)
			out := filepath.Join(root, "disabled-out.json")
			args := []string{mod, "--durations", dur, "--scratch", filepath.Join(root, "scratch")}
			if mode == "cached" {
				args = append(args, "--cache")
			}
			code, stdout, stderr := runCLIInSubprocess(t, args, map[string]string{"TILLR_RUN_ID": "", DisableFailedOutEnv: out}, root)
			if code != 0 {
				t.Fatalf("exit %d, want 0: every failure is a failed test\nstdout: %s\nstderr: %s", code, stdout, stderr)
			}
			got := selectors(readDisabledFailures(t, out))
			want := []string{"go-test:tools/m:example.com/m:TestBroken", "go-test:tools/m:example.com/m:TestParent/bad_one"}
			if strings.Join(got, ",") != strings.Join(want, ",") {
				t.Fatalf("disabled = %v, want %v (the leaf subtest, never its parent or passing sibling)", got, want)
			}
			if f := readDisabledFailures(t, out)[0]; f.FirstLine == "" || f.Output == "" {
				t.Fatalf("an entry carries its first output line and slice: %+v", f)
			}
		})
	}
}

func TestWithoutTheProofSettingAFailedTestStillFailsTheRun(t *testing.T) {
	root, mod, dur := writeDisabledFixture(t, emptyDisabledList)
	code, _, stderr := runCLIInSubprocess(t, []string{mod, "--durations", dur, "--scratch", filepath.Join(root, "scratch")}, map[string]string{"TILLR_RUN_ID": ""}, root)
	if code != 1 || !strings.Contains(stderr, "TestBroken") {
		t.Fatalf("exit %d, stderr %s: a lane or hand run never disables a test", code, stderr)
	}
}

func TestAFailureWithNoTestToNameFailsTheRunButOtherPackagesStillDisable(t *testing.T) {
	for _, mode := range []string{"uncached", "cached"} {
		t.Run(mode, func(t *testing.T) {
			root, mod, dur := writeDisabledFixture(t, emptyDisabledList)
			crash := filepath.Join(mod, "crash")
			if err := os.MkdirAll(crash, 0o755); err != nil {
				t.Fatal(err)
			}
			src := "package crash\n\nimport \"testing\"\n\nfunc TestFine(t *testing.T) {}\n\nfunc TestCrashes(t *testing.T) { panic(\"boom\") }\n"
			if err := os.WriteFile(filepath.Join(crash, "crash_test.go"), []byte(src), 0o644); err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(root, "disabled-out.json")
			args := []string{mod, "--durations", dur, "--scratch", filepath.Join(root, "scratch")}
			if mode == "cached" {
				args = append(args, "--cache")
			}
			code, _, stderr := runCLIInSubprocess(t, args, map[string]string{"TILLR_RUN_ID": "", DisableFailedOutEnv: out}, root)
			if code != 1 || !strings.Contains(stderr, "TestCrashes") {
				t.Fatalf("exit %d, stderr %s: a panic has no single test to disable, so the run fails", code, stderr)
			}
			for _, sel := range selectors(readDisabledFailures(t, out)) {
				if strings.Contains(sel, "/crash:") {
					t.Fatalf("nothing in the crashed package is disabled: %s", sel)
				}
			}
			if got := selectors(readDisabledFailures(t, out)); len(got) != 2 {
				t.Fatalf("the failures of the other package are still disabled: %v", got)
			}
		})
	}
}
