package gatespans

import (
	"context"
	"fmt"
	"github.com/mschulkind-oss/tillr-gate/shards"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func initGatespansGitRepo(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init")
	runGit("config", "user.name", "Test")
	runGit("config", "user.email", "test@example.com")

	if err := os.MkdirAll(filepath.Join(dir, "tools", "tillr-drain", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tools", "tillr-drain", "go.mod"), []byte("module github.com/mschulkind-oss/tillr-drain\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tools", "tillr-drain", "sub", "sub_test.go"), []byte("package sub\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "tools", "gate", "checks"), 0o755); err != nil {
		t.Fatal(err)
	}
	decl := `{"id":"go-test-tillr-drain","label":"tools/tillr-drain's whole Go suite passes","scope":"tree","tier":"heavy","reads":["tools/tillr-drain/"],"command":["true"]}`
	if err := os.WriteFile(filepath.Join(dir, "tools", "gate", "checks", "go-test-tillr-drain.json"), []byte(decl), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-m", "init")
	rev := runGit("rev-parse", "HEAD")
	return dir, rev
}

func writeFakeGateScript(t *testing.T, dir, body string) string {
	t.Helper()
	p := filepath.Join(dir, "fake-gate.sh")
	if err := os.WriteFile(p, []byte("#!/bin/sh\nset -eu\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestGoSuiteProofIDs(t *testing.T) {
	t.Parallel()
	if got := GoSuiteProofIDs("go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestFoo"); !slices.Equal(got, []string{"go-test-tillr-drain", "go-tool/tools-tillr-drain-s-whole-suite-passes"}) {
		t.Fatalf("GoSuiteProofIDs(tillr-drain) = %v", got)
	}
	if got := GoSuiteProofIDs("go-test:tools/gate:github.com/mschulkind-oss/gate:TestBar"); !slices.Equal(got, []string{"go-test-gate", "go-tool/tools-gate-s-whole-suite-passes"}) {
		t.Fatalf("GoSuiteProofIDs(gate) = %v", got)
	}
	if got := GoSuiteProofIDs("not-a-go-test"); got != nil {
		t.Fatalf("GoSuiteProofIDs(other) = %v, want nil", got)
	}
}

func TestDeclarationGoSuiteFailuresAndJudgeHeavySplitting(t *testing.T) {
	t.Parallel()
	dir, rev := initGatespansGitRepo(t)
	laneRoot := t.TempDir()
	scriptDir := t.TempDir()
	// The reported tests must be declared by the package they fail in.
	subTests := "package sub\n\nimport \"testing\"\n\nfunc TestAlpha(t *testing.T) {}\n\nfunc TestBeta(t *testing.T) {}\n\nfunc TestHung(t *testing.T) {}\n"
	if err := os.WriteFile(filepath.Join(dir, "tools", "tillr-drain", "sub", "sub_test.go"), []byte(subTests), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Pinnable multi-case failure -> emits per-case go-test: checks with Reads: nil and per-test logs.
	gatePin := writeFakeGateScript(t, scriptDir, `
logs=""
only=""
while [ "$#" -gt 0 ]; do
	case "$1" in
		--logs) logs="$2"; shift 2 ;;
		--only) only="$2"; shift 2 ;;
		*) shift ;;
	esac
done
mkdir -p "$logs"
cat > "$logs/00-go-test-tillr-drain.log" <<'EOF'
=== RUN   TestAlpha
    sub_test.go:10: alpha failed
--- FAIL: TestAlpha (0.01s)
=== RUN   TestBeta
    sub_test.go:20: beta failed
--- FAIL: TestBeta (0.02s)
FAIL
FAIL	github.com/mschulkind-oss/tillr-drain/sub	0.05s
EOF
printf 'triage\n' > "$logs/00-go-test-tillr-drain.triage.log"
printf '{"kind":"gate.verdict","payload":{"checks":[{"check_id":"%s","result":"fail","duration_ms":12,"log_ref":"%s/00-go-test-tillr-drain.triage.log"}]}}\n' "$only" "$logs"
`)

	cfg := HeavyJudgeConfig{LaneRoot: laneRoot, GateProgram: gatePin}
	ctx := context.WithValue(context.Background(), HeavyUnownedKey{}, true)

	checks, err := JudgeHeavy(ctx, cfg, dir, "")
	if err != nil {
		t.Fatalf("JudgeHeavy(\"\") error: %v", err)
	}
	if len(checks) != 2 {
		t.Fatalf("len(checks) = %d, want 2: %+v", len(checks), checks)
	}
	wantIDs := []string{
		"go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/sub:TestAlpha",
		"go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/sub:TestBeta",
	}
	wantLogsDir := filepath.Join(laneRoot, ".rolling", "logs", rev) + string(filepath.Separator)
	for i, c := range checks {
		if c.CheckID != wantIDs[i] {
			t.Fatalf("checks[%d].CheckID = %q, want %q", i, c.CheckID, wantIDs[i])
		}
		if c.ParentCheckID != "go-test-tillr-drain" {
			t.Fatalf("checks[%d].ParentCheckID = %q, want go-test-tillr-drain", i, c.ParentCheckID)
		}
		if c.Reads != nil {
			t.Fatalf("checks[%d].Reads = %v, want nil", i, c.Reads)
		}
		if c.GoTimedOut {
			t.Fatalf("checks[%d].GoTimedOut = true, want false", i)
		}
		if c.LogPath == "" || c.LogPath != c.LogRef || !strings.HasPrefix(c.LogPath, wantLogsDir) {
			t.Fatalf("checks[%d] log paths = (%q, %q), want under %q", i, c.LogPath, c.LogRef, wantLogsDir)
		}
		raw, err := os.ReadFile(c.LogPath)
		if err != nil || len(raw) == 0 {
			t.Fatalf("reading per-test log %q: %v (%q)", c.LogPath, err, raw)
		}
	}

	// 2. only != "" preserves single-check return.
	single, err := JudgeHeavy(ctx, cfg, dir, "go-test-tillr-drain")
	if err != nil {
		t.Fatalf("JudgeHeavy(only) error: %v", err)
	}
	if len(single) != 1 || single[0].CheckID != "go-test-tillr-drain" {
		t.Fatalf("JudgeHeavy(only) = %+v, want single go-test-tillr-drain check", single)
	}

	// 3. Timeout panic sets GoTimedOut = true on the pinned test.
	timeoutLog := filepath.Join(t.TempDir(), "timeout.log")
	if err := os.WriteFile(timeoutLog, []byte("=== RUN   TestHung\npanic: test timed out after 10m0s\n--- FAIL: TestHung (600.00s)\nFAIL\tgithub.com/mschulkind-oss/tillr-drain/sub\t600.00s\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	timedOut := DeclarationGoSuiteFailures(ctx, laneRoot, dir, "go-test-tillr-drain", HeavyDeclaration{Reads: []string{"tools/tillr-drain/"}}, HeavyCheck{
		CheckID: "go-test-tillr-drain",
		Result:  "fail",
		Reads:   []string{"tools/tillr-drain/"},
		LogRef:  timeoutLog,
	})
	if len(timedOut) != 1 || timedOut[0].CheckID != "go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/sub:TestHung" || !timedOut[0].GoTimedOut {
		t.Fatalf("timedOut = %+v, want single GoTimedOut TestHung", timedOut)
	}

	// 4. Build failure falls back to the single parent suite HeavyCheck.
	buildFailLog := filepath.Join(t.TempDir(), "build-fail.log")
	if err := os.WriteFile(buildFailLog, []byte("FAIL\tgithub.com/mschulkind-oss/tillr-drain/sub [build failed]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	suite := HeavyCheck{
		CheckID: "go-test-tillr-drain",
		Result:  "fail",
		Reads:   []string{"tools/tillr-drain/"},
		LogRef:  buildFailLog,
	}
	fallback := DeclarationGoSuiteFailures(ctx, laneRoot, dir, "go-test-tillr-drain", HeavyDeclaration{Reads: []string{"tools/tillr-drain/"}}, suite)
	if len(fallback) != 1 || fallback[0].CheckID != "go-test-tillr-drain" || len(fallback[0].Reads) != 1 {
		t.Fatalf("build-failure fallback = %+v, want parent suite check", fallback)
	}

	// 5. Stalls >= 2 falls back to the single parent suite HeavyCheck.
	stalledSuite := suite
	stalledSuite.Stalls = 2
	stalled := DeclarationGoSuiteFailures(ctx, laneRoot, dir, "go-test-tillr-drain", HeavyDeclaration{Reads: []string{"tools/tillr-drain/"}}, stalledSuite)
	if len(stalled) != 1 || stalled[0].CheckID != "go-test-tillr-drain" {
		t.Fatalf("stalled fallback = %+v, want parent suite check", stalled)
	}
}

func TestDeclarationGoSuiteFailuresKeepsMixedShardPackagesSeparate(t *testing.T) {
	t.Parallel()
	dir, _ := initGatespansGitRepo(t)
	holdrulesDir := filepath.Join(dir, "tools", "tillr-drain", "holdrules")
	if err := os.MkdirAll(holdrulesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(holdrulesDir, "holdrules_test.go"), []byte("package holdrules\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	const module = "github.com/mschulkind-oss/tillr-drain"
	const sameName = "TestSameName"
	var log strings.Builder
	log.WriteString("go-test-shards: " + module + "/sub shard 0 failed (exit 1):")
	for i := 0; i < 33; i++ {
		fmt.Fprintf(&log, " TestDrain%02d,", i)
	}
	log.WriteString(" " + sameName + "\n")
	log.WriteString("go-test-shards: " + module + "/holdrules shard 0 failed (exit 1): " + sameName + "\n")
	for i := 0; i < 33; i++ {
		fmt.Fprintf(&log, "=== RUN   TestDrain%02d\n--- FAIL: TestDrain%02d (0.01s)\n", i, i)
	}
	log.WriteString("=== RUN   " + sameName + "\n--- FAIL: " + sameName + " (0.01s)\n")
	log.WriteString("=== RUN   " + sameName + "\n--- FAIL: " + sameName + " (0.01s)\n")
	log.WriteString("FAIL\nFAIL\t" + module + "/holdrules\t0.01s\nFAIL\nFAIL\t" + module + "/sub\t0.02s\n")
	logPath := filepath.Join(t.TempDir(), "mixed.log")
	if err := os.WriteFile(logPath, []byte(log.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	got := DeclarationGoSuiteFailures(context.Background(), "", dir, "go-test-tillr-drain", HeavyDeclaration{}, HeavyCheck{
		CheckID: "go-test-tillr-drain",
		Result:  "fail",
		LogRef:  logPath,
	})
	var drainCases, holdrulesCases []string
	for _, check := range got {
		if !strings.HasPrefix(check.CheckID, "go-test:") {
			t.Fatalf("mixed shard fell back to suite: %+v", got)
		}
		parts := strings.SplitN(strings.TrimPrefix(check.CheckID, "go-test:"), ":", 3)
		if len(parts) != 3 {
			t.Fatalf("malformed selector %q", check.CheckID)
		}
		switch parts[1] {
		case module + "/sub":
			drainCases = append(drainCases, parts[2])
		case module + "/holdrules":
			holdrulesCases = append(holdrulesCases, parts[2])
		default:
			t.Fatalf("unexpected package alias in selector %q", check.CheckID)
		}
	}
	if len(drainCases) != 34 || len(holdrulesCases) != 1 || holdrulesCases[0] != sameName {
		t.Fatalf("mixed selectors = %d drain, %v holdrules; want 34 drain and only %s in holdrules", len(drainCases), holdrulesCases, sameName)
	}
	if !slices.Contains(drainCases, sameName) {
		t.Fatalf("same-name drain selector missing: %v", drainCases)
	}
}

func TestDeclarationGoSuiteFailuresDoesNotClaimUndefinedTestByFooter(t *testing.T) {
	t.Parallel()
	dir, _ := initGatespansGitRepo(t)
	const module = "github.com/mschulkind-oss/tillr-drain"
	for _, d := range []string{"drain", "holdrules"} {
		if err := os.MkdirAll(filepath.Join(dir, "tools", "tillr-drain", d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "tools", "tillr-drain", "drain", "dst_test.go"), []byte("package drain\n\nimport \"testing\"\n\nfunc TestDSTOnlyInDrain(t *testing.T) {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tools", "tillr-drain", "holdrules", "holdrules_test.go"), []byte("package holdrules\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func(name, body string) []HeavyCheck {
		logPath := filepath.Join(t.TempDir(), name+".log")
		if err := os.WriteFile(logPath, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return DeclarationGoSuiteFailures(context.Background(), "", dir, "go-test-tillr-drain", HeavyDeclaration{}, HeavyCheck{
			CheckID: "go-test-tillr-drain", Result: "fail", LogRef: logPath,
		})
	}
	// The drain footer is absent: the name must not be pinned to holdrules.
	got := run("no-drain-footer", "=== RUN   TestDSTOnlyInDrain\n--- FAIL: TestDSTOnlyInDrain (0.01s)\nFAIL\nFAIL\t"+module+"/holdrules\t0.01s\n")
	for _, c := range got {
		if strings.HasSuffix(c.CheckID, "/holdrules:TestDSTOnlyInDrain") {
			t.Fatalf("drain-only failure pinned to holdrules: %+v", got)
		}
	}
	// With the drain footer after the bare FAIL, the name belongs to drain only.
	got = run("drain-footer", "=== RUN   TestDSTOnlyInDrain\n--- FAIL: TestDSTOnlyInDrain (0.01s)\nFAIL\nFAIL\t"+module+"/drain\t0.01s\nok  \t"+module+"/holdrules\t0.01s\n")
	if len(got) != 1 || got[0].CheckID != "go-test:tools/tillr-drain:"+module+"/drain:TestDSTOnlyInDrain" {
		t.Fatalf("drain-footer selectors = %+v, want single drain:TestDSTOnlyInDrain", got)
	}
}

// The fixture re-enters the real shards CLI, including its subprocess guard.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "shards" {
		os.Exit(shards.RunCLI(os.Args[2:]))
	}
	os.Exit(m.Run())
}

func TestJudgeHeavyPersistsNamedGoInventoryAcrossTimeout(t *testing.T) {
	dir, _ := initGatespansGitRepo(t)
	tests := `package sub
import ("testing"; "time")
func TestAComplete(t *testing.T) {}
func TestBFail(t *testing.T) { t.Error("fixture failure") }
func TestCSkip(t *testing.T) { t.Skip("fixture skip") }
func TestDTimeout(t *testing.T) { t.Run("culprit", func(*testing.T) { time.Sleep(time.Hour) }) }
func TestENeverStarted(t *testing.T) {}
`
	if err := os.WriteFile(filepath.Join(dir, "tools/tillr-drain/sub/sub_test.go"), []byte(tests), 0600); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOWORK", "off")
	script := writeFakeGateScript(t, t.TempDir(), fmt.Sprintf(`
while [ "$1" != --logs ]; do shift; done
logs="$2"
mkdir -p "$logs"
status=0
printf '{}\n' > tools/go-test-durations.json
TILLR_GATE_FAIL_FAST=1 %q shards tools/tillr-drain -k 1 --cache --timeout 1s --scratch %q > "$logs/fixture.log" 2>&1 || status=$?
test "$status" -eq 1
printf '{"kind":"gate.verdict","payload":{"checks":[{"check_id":"go-test-tillr-drain","result":"fail","log_ref":"%%s/fixture.log"}]}}\n' "$logs"
`, exe, t.TempDir()))
	ctx := context.WithValue(context.Background(), HeavyUnownedKey{}, true)
	checks, err := JudgeHeavy(ctx, HeavyJudgeConfig{LaneRoot: t.TempDir(), GateProgram: script}, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(checks) != 2 || !strings.HasSuffix(checks[0].CheckID, ":TestBFail") || checks[0].GoTimedOut || !strings.HasSuffix(checks[1].CheckID, ":TestDTimeout/culprit") || !checks[1].GoTimedOut {
		if len(checks) > 0 {
			raw, _ := os.ReadFile(checks[0].LogRef)
			t.Logf("gate log: %s", string(raw))
		}
		t.Fatalf("expected named failure and exact timeout culprit, got %+v", checks)
	}
	path := goInventoryPath(checks[0].Detail)
	inventory := readGoInventory(path)
	if inventory.incomplete {
		t.Fatalf("inventory %s unexpectedly incomplete: %+v", path, inventory)
	}
	got := map[string]string{}
	for _, c := range inventory.cases {
		got[c.name] = c.outcome
	}
	want := map[string]string{"TestAComplete": "pass", "TestBFail": "fail", "TestCSkip": "skip", "TestDTimeout": "timeout", "TestDTimeout/culprit": "timeout", "TestENeverStarted": "unexecuted"}
	if !maps.Equal(want, got) {
		t.Fatalf("persisted outcomes = %v, want %v", got, want)
	}
}

func TestJudgeHeavyReportsMissingAndTruncatedGoInventory(t *testing.T) {
	for _, tc := range []struct{ name, evidence, want string }{
		{"missing", "", "0 pass, 0 fail, 0 skip"},
		{"go-test-json", `while [ "$1" != --logs ]; do shift; done
logs="$2"
mkdir -p "$logs"
cat > "$logs/fixture.log" <<'EOF'
{"Package":"github.com/mschulkind-oss/tillr-drain/sub","Test":"TestPassed","Action":"pass"}
{"Package":"github.com/mschulkind-oss/tillr-drain/sub","Test":"TestSkipped","Action":"skip"}
{"Package":"github.com/mschulkind-oss/tillr-drain/sub","Test":"TestKept","Action":"fail"}
{"Package":"github.com/mschulkind-oss/tillr-drain/sub","Test":"TestRunning","Action":"run"}
EOF`, "1 pass, 1 fail, 1 skip"},
		{"truncated", `cat > "$TILLR_GO_SHARDS_INVENTORY_OUT" <<'EOF'
{"kind":"assignment","package":"github.com/mschulkind-oss/tillr-drain/sub","assigned":["TestKept","TestMissing"]}
{"kind":"result","package":"github.com/mschulkind-oss/tillr-drain/sub","tests":[{"name":"TestKept","outcome":"fail"}]}
{"kind":
EOF`, "0 pass, 1 fail, 0 skip"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, _ := initGatespansGitRepo(t)
			script := writeFakeGateScript(t, t.TempDir(), tc.evidence+`
log_ref=""
if [ "${logs:-}" ]; then log_ref="$logs/fixture.log"; fi
printf '{"kind":"gate.verdict","payload":{"checks":[{"check_id":"go-test-tillr-drain","result":"fail","log_ref":"%s"}]}}\n' "$log_ref"
`)
			ctx := context.WithValue(context.Background(), HeavyUnownedKey{}, true)
			checks, err := JudgeHeavy(ctx, HeavyJudgeConfig{LaneRoot: t.TempDir(), GateProgram: script}, dir, "")
			if err != nil {
				t.Fatal(err)
			}
			if len(checks) != 1 || checks[0].Result != "fail" || !strings.Contains(checks[0].Detail, "Go test inventory incomplete:") || !strings.Contains(checks[0].Detail, tc.want) {
				t.Fatalf("want bounded red diagnosis, got %+v", checks)
			}
			if tc.name != "missing" && !strings.HasSuffix(checks[0].CheckID, ":TestKept") {
				t.Fatalf("lost named failure: %+v", checks)
			}
		})
	}
}

func TestGoInventoryRedCasesKeepsParentTimeoutWithChildFailure(t *testing.T) {
	inventory := goInventory{cases: []goInventoryCase{
		{"example/pkg", "TestParent", "timeout"},
		{"example/pkg", "TestParent/child", "fail"},
	}}
	if got := inventory.redCases(); !slices.Equal(got, inventory.cases) {
		t.Fatalf("want both the unfinished parent and its failed child, got %v", got)
	}
}
