package roll

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/stallwatch"
	"golang.org/x/sys/unix"
)

const hangGuard = 5 * time.Minute

func TestFailureDetail(t *testing.T) {
	err := &ExitError{
		Cause:    errors.New("exit status 1"),
		ExitCode: 1,
		Stdout: strings.Join([]string{
			"tillr-sqlite open something",
			"go-test-shards: tools/tillr-drain waiting for a test slot",
			"tools/tillr-drain shard 2 failed (exit 1): TestAlpha, TestBeta",
			"--- FAIL: TestAlpha (0.01s)",
			"    alpha_test.go:10: expected 1, got 2",
			"    === RUN   TestIgnored",
			"    --- PASS: TestPass (0.00s)",
		}, "\n"),
	}
	got := FailureDetail(err)
	if !strings.Contains(got, "go-test-shards: tools/tillr-drain shard 2 failed (exit 1): TestAlpha, TestBeta") {
		t.Fatalf("missing normalized shard line in %q", got)
	}
	if !strings.Contains(got, "alpha_test.go:10: expected 1, got 2") {
		t.Fatalf("missing diagnostic line in %q", got)
	}
	if strings.Contains(got, "tillr-sqlite") || strings.Contains(got, "waiting for a test slot") || strings.Contains(got, "--- PASS:") {
		t.Fatalf("filtered line leaked into %q", got)
	}
}

func TestSteppedMapsExitIncompatible(t *testing.T) {
	err := Stepped("loop check", func() error {
		return &ExitError{Cause: errors.New("exit 3"), ExitCode: ExitIncompatible, Stderr: "incompatible"}
	})
	var rf *RollFailedError
	if !errors.As(err, &rf) {
		t.Fatalf("expected RollFailedError, got %T", err)
	}
	if rf.Step != "store check" {
		t.Fatalf("expected step 'store check', got %q", rf.Step)
	}
}

func TestBuildsAndRecordFailure(t *testing.T) {
	dir := t.TempDir()
	store := filepath.Join(dir, "state.db")
	p := installProviders(t)
	p.setBuilds(t, map[string]string{"drain": "abc123"})

	facts, err := Builds(store, nil)
	if err != nil {
		t.Fatal(err)
	}
	if facts["drain"].Revision != "abc123" || facts["drain"].Seq != 3 || facts["drain"].Digest == "" {
		t.Fatalf("unexpected facts: %+v", facts)
	}

	var errBuf bytes.Buffer
	deps := &Deps{Stderr: &errBuf}
	RecordFailure(deps, store, "abc123def4567890", "build tillr-drain", "compile\nfailed")
	if errBuf.Len() != 0 {
		t.Fatalf("unexpected stderr: %s", errBuf.String())
	}
	recorded := p.recorded(t)
	if len(recorded) != 1 || recorded[0]["commit"] != "abc123def4567890" || recorded[0]["step"] != "build tillr-drain" || recorded[0]["detail"] != "compile failed" {
		t.Fatalf("roll-failed invocations = %v", recorded)
	}

	// A drain that cannot record a store check failure leaves roll-alarm.json.
	p.refuseRecords(t)
	badStore := filepath.Join(dir, "missing.db")
	errBuf.Reset()
	RecordFailure(deps, badStore, "abc123def4567890", "store check", "schema mismatch")
	if !strings.Contains(errBuf.String(), "could not record the failed roll of abc123def456") {
		t.Fatalf("expected stderr warning, got %q", errBuf.String())
	}
	alarmBytes, err := os.ReadFile(badStore + ".roll-alarm.json")
	if err != nil {
		t.Fatalf("expected alarm file: %v", err)
	}
	var alarm map[string]any
	if err := json.Unmarshal(alarmBytes, &alarm); err != nil {
		t.Fatal(err)
	}
	if alarm["mover"] != "operator" || alarm["step"] != "store check" {
		t.Fatalf("unexpected alarm payload: %+v", alarm)
	}
}

func TestBuildsTreatsADrainWithoutTheFaceAsUnknown(t *testing.T) {
	installProviders(t)
	var errBuf bytes.Buffer
	deps := &Deps{Run: func(args []string, opts RunOpts) (CmdResult, error) {
		return CmdResult{}, &ExitError{ExitCode: ExitUsage}
	}, Stderr: &errBuf}
	facts, err := Builds(filepath.Join(t.TempDir(), "state.db"), deps)
	if err != nil || len(facts) != 0 {
		t.Fatalf("Builds = %v, %v; want no facts and no error", facts, err)
	}
	if !strings.Contains(errBuf.String(), "no build-facts face") {
		t.Fatalf("stderr = %q", errBuf.String())
	}
}

func TestDefaultRestartReadsTheAnswerRecordNotPrintedLines(t *testing.T) {
	live := t.TempDir()
	for role, example := range map[string]string{"drain": "answer-restarted.json", "view": "answer-refused.json"} {
		body := fmt.Sprintf("#!/bin/sh\ncat '%s'\n", filepath.Join(drainContractDir, "restart", example))
		if role == "view" {
			body += "exit 1\n"
		}
		if err := os.WriteFile(filepath.Join(live, "tillr-"+role), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if got := defaultRestart(live, "/root", "drain"); got != "restarted" {
		t.Fatalf("drain answer = %q, want restarted", got)
	}
	if got := defaultRestart(live, "/root", "view"); got != "refused" {
		t.Fatalf("view answer = %q, want refused", got)
	}
	if err := os.WriteFile(filepath.Join(live, "tillr-view"), []byte("#!/bin/sh\necho garbage\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := defaultRestart(live, "/root", "view"); got != "error" {
		t.Fatalf("garbage answer = %q, want error", got)
	}
}

func TestDefaultRestartDistinguishesDelayedAcknowledgmentFromRefusal(t *testing.T) {
	refusal, err := os.ReadFile(filepath.Join(drainContractDir, "restart", "answer-refused.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, delay, want, diagnostic string
	}{
		{"acknowledgment delayed past deadline", "IFS= read -r ready < acknowledgment-gate\n", "error", "tillr-roll: restart drain timed out: context deadline exceeded (last confirmed milestone: restart command started; no acknowledgment received)"},
		{"typed refusal", "", "refused", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			live := t.TempDir()
			program := filepath.Join(live, "tillr-drain")
			marker := filepath.Join(live, "child-started")
			if err := unix.Mkfifo(filepath.Join(live, "acknowledgment-gate"), 0o600); err != nil {
				t.Fatal(err)
			}
			script := fmt.Sprintf("#!/bin/sh\ncd '%s' || exit 2\n: > child-started\n%scat <<'ACK'\n%s\nACK\nexit 1\n", live, tt.delay, refusal)
			if err := os.WriteFile(program, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			stderrPath := filepath.Join(t.TempDir(), "stderr")
			stderr, err := os.Create(stderrPath)
			if err != nil {
				t.Fatal(err)
			}
			defer stderr.Close()
			oldStderr := os.Stderr
			os.Stderr = stderr
			defer func() { os.Stderr = oldStderr }()
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			got := defaultRestart(live, "/root", "drain", ctx)
			if _, err := os.Stat(marker); err != nil {
				t.Fatalf("child did not reach the acknowledgment step: %v", err)
			}
			logged, err := os.ReadFile(stderrPath)
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want || strings.TrimSpace(string(logged)) != tt.diagnostic {
				t.Fatalf("restart = %q, stderr = %q; want %q, %q", got, logged, tt.want, tt.diagnostic)
			}
		})
	}
}

func TestSchemaRollRequiredReadsTheCheckRecord(t *testing.T) {
	for example, want := range map[string]bool{"schema-roll.json": true, "no-schema-roll.json": false} {
		raw, err := os.ReadFile(filepath.Join(drainContractDir, "loop-check", example))
		if err != nil {
			t.Fatal(err)
		}
		if got := schemaRollRequired(string(raw)); got != want {
			t.Fatalf("%s: schemaRollRequired = %v, want %v", example, got, want)
		}
	}
	if schemaRollRequired("") || !schemaRollRequired(SchemaRollRecord) {
		t.Fatal("empty output must mean no schema roll, and SchemaRollRecord must mean one")
	}
}

type failFlushWriter struct {
	bytes.Buffer
	flushErr error
}

func (w *failFlushWriter) Flush() error {
	return w.flushErr
}

func TestReportFlushErrorAndMismatch(t *testing.T) {
	dir := t.TempDir()
	live := filepath.Join(dir, "bin")
	if err := os.MkdirAll(live, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(live, "tillr-drain"), []byte("bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	d, err := Digest(filepath.Join(live, "tillr-drain"))
	if err != nil {
		t.Fatal(err)
	}

	old := map[string]BuildFact{"drain": {Revision: "oldrev"}}
	newFacts := map[string]BuildFact{"drain": {Revision: "newrev", Digest: d}}
	answers := map[string]string{"drain": "restarted", "view": "not-requested"}

	var out bytes.Buffer
	status, err := Report(old, newFacts, answers, []string{"drain", "view"}, live, &out)
	if err != nil || status != 0 {
		t.Fatalf("status=%d err=%v out=%q", status, err, out.String())
	}
	if !strings.Contains(out.String(), "drain: old=oldrev new=newrev answer=restarted\n") {
		t.Fatalf("unexpected output: %q", out.String())
	}

	fw := &failFlushWriter{flushErr: errors.New("no space left")}
	status, err = Report(old, newFacts, answers, []string{"drain", "view"}, live, fw)
	if err == nil || status != 1 {
		t.Fatalf("expected flush error, got status=%d err=%v", status, err)
	}
}

func TestWatchRetirementAndSettle(t *testing.T) {
	dir := t.TempDir()
	live := filepath.Join(dir, "bin")
	if err := os.MkdirAll(live, 0o755); err != nil {
		t.Fatal(err)
	}
	watch := filepath.Join(live, "tillr-watch")
	if err := os.WriteFile(watch, []byte("watch"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, Rolled), []byte("deadbeef\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	stageName := SchemaStage + strings.Repeat("a", 64)
	marker := filepath.Join(dir, WatchRetire)
	if err := PublishWatchRetirement(marker, "deadbeef", filepath.Join(live, stageName)); err != nil {
		t.Fatal(err)
	}
	if err := SettleWatchRetirement(live, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(watch); !os.IsNotExist(err) {
		t.Fatalf("expected tillr-watch to be retired, err=%v", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("expected marker to be removed, err=%v", err)
	}
}

func TestSettleWatchRetirementMarkerUnlinkErrorRecovery(t *testing.T) {
	dir := t.TempDir()
	live := filepath.Join(dir, "bin")
	if err := os.MkdirAll(live, 0o755); err != nil {
		t.Fatal(err)
	}
	watch := filepath.Join(live, "tillr-watch")
	if err := os.WriteFile(watch, []byte("watch-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, Rolled), []byte("deadbeef\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stageName := SchemaStage + strings.Repeat("a", 64)
	marker := filepath.Join(dir, WatchRetire)
	if err := PublishWatchRetirement(marker, "deadbeef", filepath.Join(live, stageName)); err != nil {
		t.Fatal(err)
	}
	markerBytes, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}

	deps := &Deps{
		Remove: func(path string) error {
			if path == marker {
				return os.ErrPermission
			}
			return os.Remove(path)
		},
	}
	err = SettleWatchRetirement(live, deps)
	if !errors.Is(err, os.ErrPermission) {
		t.Fatalf("expected ErrPermission, got %v", err)
	}
	gotWatch, err := os.ReadFile(watch)
	if err != nil || string(gotWatch) != "watch-binary" {
		t.Fatalf("expected tillr-watch restored, got %q err=%v", string(gotWatch), err)
	}
	gotMarker, err := os.ReadFile(marker)
	if err != nil || !bytes.Equal(gotMarker, markerBytes) {
		t.Fatalf("expected marker intact, got %q err=%v", string(gotMarker), err)
	}
	backups, err := filepath.Glob(filepath.Join(live, ".tillr-watch-*"))
	if err != nil || len(backups) != 0 {
		t.Fatalf("expected no backup left behind, got %v err=%v", backups, err)
	}
}

func TestSettleWatchRetirementBackupUnlinkErrorRecovery(t *testing.T) {
	dir := t.TempDir()
	live := filepath.Join(dir, "bin")
	if err := os.MkdirAll(live, 0o755); err != nil {
		t.Fatal(err)
	}
	watch := filepath.Join(live, "tillr-watch")
	if err := os.WriteFile(watch, []byte("watch-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, Rolled), []byte("deadbeef\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stageName := SchemaStage + strings.Repeat("b", 64)
	marker := filepath.Join(dir, WatchRetire)
	if err := PublishWatchRetirement(marker, "deadbeef", filepath.Join(live, stageName)); err != nil {
		t.Fatal(err)
	}
	markerBytes, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}

	deps := &Deps{
		Remove: func(path string) error {
			if strings.HasPrefix(filepath.Base(path), ".tillr-watch-") {
				return os.ErrPermission
			}
			return os.Remove(path)
		},
	}
	err = SettleWatchRetirement(live, deps)
	if !errors.Is(err, os.ErrPermission) {
		t.Fatalf("expected ErrPermission, got %v", err)
	}
	gotWatch, err := os.ReadFile(watch)
	if err != nil || string(gotWatch) != "watch-binary" {
		t.Fatalf("expected tillr-watch restored, got %q err=%v", string(gotWatch), err)
	}
	gotMarker, err := os.ReadFile(marker)
	if err != nil || !bytes.Equal(gotMarker, markerBytes) {
		t.Fatalf("expected marker rewritten with saved bytes, got %q err=%v", string(gotMarker), err)
	}
	backups, err := filepath.Glob(filepath.Join(live, ".tillr-watch-*"))
	if err != nil || len(backups) != 0 {
		t.Fatalf("expected no backup left behind, got %v err=%v", backups, err)
	}
}

func TestSettleWatchRetirementFallbackMarkerUnlinkError(t *testing.T) {
	dir := t.TempDir()
	live := filepath.Join(dir, "bin")
	if err := os.MkdirAll(live, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, WatchRetire)
	if err := os.WriteFile(marker, []byte("not-json"), 0o644); err != nil {
		t.Fatal(err)
	}

	deps := &Deps{
		Remove: func(path string) error {
			if path == marker {
				return os.ErrPermission
			}
			return os.Remove(path)
		},
	}
	err := SettleWatchRetirement(live, deps)
	if !errors.Is(err, os.ErrPermission) {
		t.Fatalf("expected ErrPermission, got %v", err)
	}
}

func TestEdgeInputs(t *testing.T) {
	_ = os.Getenv("TILLR_GATE_EDGE_INPUTS")
}

func repoRootForRollTest(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func clearGitRepoEnv(env []string) []string {
	kept := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE",
			"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES",
			"GIT_IMPLICIT_WORK_TREE", "GIT_NAMESPACE", "GIT_GRAFT_FILE",
			"GIT_SHALLOW_FILE", "GIT_REPLACE_REF_BASE", "GIT_NO_REPLACE_OBJECTS",
			"GIT_PREFIX", "GIT_CONFIG", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT":
			continue
		}
		kept = append(kept, entry)
	}
	return kept
}

func runGitFixture(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmdArgs := append([]string{"-C", root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid"}, args...)
	cmd := exec.Command("git", cmdArgs...)
	cmd.Env = clearGitRepoEnv(os.Environ())
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func setupRollFixture(t *testing.T, work, viewSource string) (string, string, func(args ...string) string) {
	t.Helper()
	if viewSource == "" {
		viewSource = "package main\nfunc main() {}\n"
	}
	root := filepath.Join(work, "repo")
	live := filepath.Join(work, "bin")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(live, 0o755); err != nil {
		t.Fatal(err)
	}

	git := func(args ...string) string {
		return runGitFixture(t, root, args...)
	}
	git("init", "-q")
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("/.tillr/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, module := range Modules {
		source := filepath.Join(root, "tools", "tillr-"+module)
		if err := os.MkdirAll(source, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(source, "go.mod"), []byte(fmt.Sprintf("module example.invalid/%s\n\ngo 1.23\n", module)), 0o644); err != nil {
			t.Fatal(err)
		}
		src := "package main\nfunc main() {}\n"
		if module == "view" {
			src = viewSource
		}
		if err := os.WriteFile(filepath.Join(source, "main.go"), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, cmd := range CmdPrograms {
		modDir := filepath.Join(root, "tools", cmd.Module)
		if err := os.MkdirAll(modDir, 0o755); err != nil {
			t.Fatal(err)
		}
		goMod := filepath.Join(modDir, "go.mod")
		if _, err := os.Stat(goMod); os.IsNotExist(err) {
			if err := os.WriteFile(goMod, []byte(fmt.Sprintf("module example.invalid/%s\n\ngo 1.23\n", cmd.Module)), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		pkgDir := filepath.Join(modDir, filepath.FromSlash(cmd.Pkg))
		if err := os.MkdirAll(pkgDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pkgDir, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("add", ".")
	git("commit", "-qm", "fixture source")
	revision := git("rev-parse", "HEAD")

	if err := os.MkdirAll(filepath.Join(root, ".tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	installProviders(t).setBuilds(t, map[string]string{"drain": revision, "view": revision})
	return root, live, git
}

func TestRepositoryEnablesRollAndPushAndExplainsTheInstall(t *testing.T) {
	root := repoRootForRollTest(t)
	tomlBytes, err := os.ReadFile(filepath.Join(root, ".tillr.toml"))
	if err != nil {
		t.Fatal(err)
	}

	sections := make(map[string]map[string]string)
	current := ""
	for _, rawLine := range strings.Split(string(tomlBytes), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			current = strings.TrimSpace(line[1 : len(line)-1])
			if sections[current] == nil {
				sections[current] = make(map[string]string)
			}
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok && current != "" {
			sections[current][strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}

	wantRoll := map[string]string{
		"paths":                 `["tools/tillr*/", "config/tillr/"]`,
		"command":               `"just tillr-roll --no-request"`,
		"pause_timeout_seconds": "120",
	}
	if !reflect.DeepEqual(sections["roll"], wantRoll) {
		t.Fatalf("[roll] = %+v, want %+v", sections["roll"], wantRoll)
	}
	wantPush := map[string]string{
		"what": `"after-land"`,
	}
	if !reflect.DeepEqual(sections["push"], wantPush) {
		t.Fatalf("[push] = %+v, want %+v", sections["push"], wantPush)
	}

	docSections := map[string]string{
		"tools/tillr-drain/README.md":                      "Moving a running loop onto new code",
		"yolo-packs/tillr/skills/tillr-operating/SKILL.md": "Update a running drain",
	}
	for relPath, heading := range docSections {
		t.Run(relPath, func(t *testing.T) {
			content, err := os.ReadFile(filepath.Join(root, relPath))
			if err != nil {
				t.Fatal(err)
			}
			marker := "## " + heading + "\n"
			_, after, ok := strings.Cut(string(content), marker)
			if !ok {
				t.Fatalf("heading %q not found in %s", heading, relPath)
			}
			body, _, _ := strings.Cut(after, "\n## ")
			body = strings.TrimSpace(body)
			lines := strings.Split(body, "\n")
			if len(lines) > 5 {
				t.Fatalf("section %q in %s has %d lines (> 5)", heading, relPath, len(lines))
			}
			for _, cmd := range []string{"just tillr-build", "just tillr-roll", "just tillr-restart", "yolo host apply --assert"} {
				if !strings.Contains(body, cmd) {
					t.Fatalf("section %q in %s missing %q", heading, relPath, cmd)
				}
			}
		})
	}
}

func TestLateBuildFailurePreservesEveryLiveBinary(t *testing.T) {
	repoRoot := repoRootForRollTest(t)
	work := t.TempDir()
	root := filepath.Join(work, "repo")
	live := filepath.Join(work, "bin")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(live, 0o755); err != nil {
		t.Fatal(err)
	}

	runGitFixture(t, root, "init", "-q")
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("/.tillr/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	justBytes, err := os.ReadFile(filepath.Join(repoRoot, ".justfile"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".justfile"), justBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	// Copy the tools/tillr-roll/ Go module into the fixture repo.
	rollSrc := filepath.Join(repoRoot, "tools", "tillr-roll")
	rollDst := filepath.Join(root, "tools", "tillr-roll")
	if err := os.MkdirAll(filepath.Join(rollDst, "roll"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"go.mod", "go.sum", "main.go", "roll/failure.go", "roll/lifecycle.go", "roll/prebuild.go", "roll/ratchet.go", "roll/roll.go", "roll/scenario_watch.go", "roll/types.go", "roll/web.go", "roll/zz_generated_transitions.go"} {
		data, err := os.ReadFile(filepath.Join(rollSrc, rel))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(rollDst, rel), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// The roll module shares the process-accounting watchdog with the gate.
	sharedDst := filepath.Join(root, "tools", "tillr")
	if err := os.MkdirAll(sharedDst, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"go.mod", "go.sum"} {
		data, err := os.ReadFile(filepath.Join(repoRoot, "tools", "tillr", rel))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sharedDst, rel), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, pkg := range []string{"stallwatch", "procgroup"} {
		if err := copyDir(filepath.Join(repoRoot, "tools", "tillr", pkg), filepath.Join(sharedDst, pkg)); err != nil {
			t.Fatal(err)
		}
	}

	for _, module := range Modules {
		source := filepath.Join(root, "tools", "tillr-"+module)
		if err := os.MkdirAll(source, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(source, "go.mod"), []byte(fmt.Sprintf("module example.invalid/%s\n\ngo 1.23\n", module)), 0o644); err != nil {
			t.Fatal(err)
		}
		mainSrc := "package main\nfunc main() {}\n"
		if module == "view" {
			mainSrc = "broken view source\n"
			distDir := filepath.Join(source, "web", "dist")
			if err := os.MkdirAll(distDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(distDir, "index.html"), []byte("<html>"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(source, "main.go"), []byte(mainSrc), 0o644); err != nil {
			t.Fatal(err)
		}
		name := "tillr-" + module
		if module == "cli" {
			name = "tillr"
		}
		if err := os.WriteFile(filepath.Join(live, name), []byte("old "+name), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	runGitFixture(t, root, "add", ".")
	runGitFixture(t, root, "commit", "-qm", "fixture source")
	revision := runGitFixture(t, root, "rev-parse", "HEAD")

	if err := os.MkdirAll(filepath.Join(root, ".tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	installProviders(t).setBuilds(t, map[string]string{"drain": revision, "view": revision})

	checksums := func() map[string]string {
		out := make(map[string]string)
		entries, err := os.ReadDir(live)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			b, err := os.ReadFile(filepath.Join(live, e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256(b)
			out[e.Name()] = hex.EncodeToString(sum[:])
		}
		return out
	}

	before := checksums()
	cmd := exec.Command("go", "run", ".", "--no-request")
	cmd.Dir = filepath.Join(root, "tools", "tillr-roll")
	cmd.Env = withEnvVar(os.Environ(), "YOLO_DURABLE_DIR", work)
	outBytes, err := cmd.CombinedOutput()
	out := string(outBytes)
	if err == nil {
		t.Fatalf("expected tillr-roll --no-request to fail, output:\n%s", out)
	}
	if !strings.Contains(out, "expected 'package', found broken") {
		t.Fatalf("expected parse error in output:\n%s", out)
	}
	if !strings.Contains(out, "tillr-view") {
		t.Fatalf("expected tillr-view in output:\n%s", out)
	}
	after := checksums()
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("live binaries changed after late build failure: before=%v after=%v", before, after)
	}
}

func TestRollOfACommitInstallsThatCommitWhileTheSharedCheckoutAdvances(t *testing.T) {
	t.Setenv("TILLR_ROLL_VERIFICATION", "full")
	work := t.TempDir()
	root, live, git := setupRollFixture(t, work, "")
	distDir := filepath.Join(root, "tools", "tillr-view", "web", "dist")
	if err := os.MkdirAll(distDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(distDir, "index.html"), []byte("<html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "tools/tillr-view/web/dist/index.html")
	git("commit", "-qm", "add view web dist")
	baseRev := git("rev-parse", "HEAD")
	providersOf(t).setBuilds(t, map[string]string{"drain": baseRev, "view": baseRev})
	if err := os.WriteFile(filepath.Join(root, "tools", "tillr-drain", "main.go"), []byte("package main\nfunc main() { _ = 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("commit", "-qam", "A")
	commitA := git("rev-parse", "HEAD")

	var advanced []string
	var sharded [][]string
	deps := &Deps{
		Stdout: io.Discard,
		Stderr: io.Discard,
		Run: func(args []string, opts RunOpts) (CmdResult, error) {
			if len(args) >= 2 && filepath.Base(args[0]) == "tillr-gate" && args[1] == "shards" {
				sharded = append(sharded, append([]string(nil), args...))
				return CmdResult{}, nil
			}
			res, err := Run(args, opts, nil)
			if len(args) >= 2 && args[0] == "go" && args[1] == "build" && len(advanced) == 0 {
				if wErr := os.WriteFile(filepath.Join(root, "tools", "tillr-drain", "main.go"), []byte("package main\nfunc main() { _ = 2 }\n"), 0o644); wErr != nil {
					t.Fatal(wErr)
				}
				git("commit", "-qam", "B")
				if wErr := os.WriteFile(filepath.Join(root, "tools", "tillr-cli", "main.go"), []byte("package main\nfunc main() { _ = 3 }\n"), 0o644); wErr != nil {
					t.Fatal(wErr)
				}
				advanced = append(advanced, git("rev-parse", "HEAD"))
			}
			return res, err
		},
	}

	status, err := Roll(root, live, true, commitA, deps)
	if err != nil || status != 0 {
		t.Fatalf("Roll failed: status=%d err=%v", status, err)
	}
	if len(advanced) == 0 || advanced[0] == commitA {
		t.Fatalf("expected shared checkout to advance beyond %s, got %v", commitA, advanced)
	}
	if gotHead := git("rev-parse", "HEAD"); gotHead != advanced[0] {
		t.Fatalf("HEAD = %s, want %s", gotHead, advanced[0])
	}
	for _, name := range []string{"tillr-drain", "tillr", "tillr-view", "tillr-audit"} {
		out, err := exec.Command("go", "version", "-m", filepath.Join(live, name)).CombinedOutput()
		if err != nil {
			t.Fatalf("go version -m %s failed: %v\n%s", name, err, out)
		}
		stamp := string(out)
		if !strings.Contains(stamp, "vcs.revision="+commitA) {
			t.Fatalf("%s missing vcs.revision=%s:\n%s", name, commitA, stamp)
		}
		if !strings.Contains(stamp, "vcs.modified=false") {
			t.Fatalf("%s missing vcs.modified=false:\n%s", name, stamp)
		}
	}
	rolledBytes, err := os.ReadFile(filepath.Join(filepath.Dir(live), Rolled))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(rolledBytes)) != commitA {
		t.Fatalf("rolled commit = %q, want %q", strings.TrimSpace(string(rolledBytes)), commitA)
	}
	if len(sharded) != 1 {
		t.Fatalf("expected 1 sharded test run, got %d: %v", len(sharded), sharded)
	}
	if filepath.Base(sharded[0][0]) != "tillr-gate" || sharded[0][2] != "tools/tillr-drain" {
		t.Fatalf("unexpected sharded command: %v", sharded[0])
	}
	if !reflect.DeepEqual(sharded[0][3:7], []string{"-k", "6", "--timeout", DefaultVerificationTimeout}) {
		t.Fatalf("unexpected sharded flags: %v", sharded[0][7:11])
	}
}

func TestShardedModulesMatchTheGate(t *testing.T) {
	root := repoRootForRollTest(t)
	paths, err := filepath.Glob(filepath.Join(root, "tools", "gate", "checks", "go-test-*.json"))
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`go run -C tools/tillr-gate \. shards (tools/[\w-]+) -k`)
	gateSharded := make(map[string]bool)
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		var check struct {
			Command []string `json:"command"`
		}
		if err := json.Unmarshal(b, &check); err != nil {
			t.Fatal(err)
		}
		if m := re.FindStringSubmatch(strings.Join(check.Command, " ")); len(m) == 2 {
			gateSharded[m[1]] = true
		}
	}
	if len(gateSharded) != 16 {
		t.Fatalf("gate shards %d modules, want all 16: %v", len(gateSharded), gateSharded)
	}
	wantSharded := make(map[string]bool, len(Sharded))
	for _, s := range Sharded {
		wantSharded[s] = true
	}
	if !reflect.DeepEqual(gateSharded, wantSharded) {
		t.Fatalf("gate sharded=%v != Sharded=%v", gateSharded, wantSharded)
	}
}

func TestRequestsDuringARollYieldOneFurtherRollOfTheNewestTip(t *testing.T) {
	work := t.TempDir()
	root, live, git := setupRollFixture(t, work, "")
	first := git("rev-parse", "HEAD")

	var mu sync.Mutex
	var rolled []string
	started := make(chan struct{})
	release := make(chan struct{})
	waiting := make(chan struct{}, 4)

	deps := &Deps{
		Stdout: io.Discard,
		OnWait: func() {
			waiting <- struct{}{}
		},
		RollCommit: func(r, l, tip string, noRequest bool, store string) (int, error) {
			mu.Lock()
			rolled = append(rolled, tip)
			n := len(rolled)
			mu.Unlock()
			if err := os.WriteFile(filepath.Join(filepath.Dir(l), Rolled), []byte(tip+"\n"), 0o644); err != nil {
				return 1, err
			}
			if n == 1 {
				close(started)
				select {
				case <-release:
				case <-time.After(hangGuard):
					return 1, errors.New("timed out waiting for release")
				}
			}
			return 0, nil
		},
	}

	type result struct {
		status int
		err    error
	}
	ch1 := make(chan result, 1)
	ch2 := make(chan result, 1)
	ch3 := make(chan result, 1)

	go func() {
		s, e := Roll(root, live, true, "", deps)
		ch1 <- result{s, e}
	}()
	select {
	case <-started:
	case <-time.After(hangGuard):
		t.Fatal("timed out waiting for first roll to start")
	}

	if err := os.WriteFile(filepath.Join(root, "second"), []byte("b"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-qm", "B")
	go func() {
		s, e := Roll(root, live, true, "", deps)
		ch2 <- result{s, e}
	}()
	select {
	case <-waiting:
	case <-time.After(hangGuard):
		t.Fatal("timed out waiting for second roll to block on lock")
	}

	if err := os.WriteFile(filepath.Join(root, "third"), []byte("c"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-qm", "C")
	newest := git("rev-parse", "HEAD")
	go func() {
		s, e := Roll(root, live, true, "", deps)
		ch3 <- result{s, e}
	}()
	select {
	case <-waiting:
	case <-time.After(hangGuard):
		t.Fatal("timed out waiting for third roll to block on lock")
	}

	close(release)
	for i, ch := range []chan result{ch1, ch2, ch3} {
		select {
		case res := <-ch:
			if res.err != nil || res.status != 0 {
				t.Fatalf("goroutine %d failed: status=%d err=%v", i+1, res.status, res.err)
			}
		case <-time.After(hangGuard):
			t.Fatalf("goroutine %d timed out", i+1)
		}
	}
	if !reflect.DeepEqual(rolled, []string{first, newest}) {
		t.Fatalf("rolled = %v, want [%s %s]", rolled, first, newest)
	}
}

func TestRollWithModuleVerificationDoesNotCoalesceWithWaitingRoll(t *testing.T) {
	work, root, live, _, tip := setupLifecycleFixture(t, false)
	lock, err := os.OpenFile(filepath.Join(work, "tillr-roll.lock"), os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	var rolled bool
	deps := &Deps{
		VerifyModules: true,
		Stdout:        io.Discard,
		Git:           func(string, ...string) (string, error) { return tip, nil },
		OnWait: func() {
			if err := os.WriteFile(filepath.Join(work, Rolled), []byte(tip+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := unix.Flock(int(lock.Fd()), unix.LOCK_UN); err != nil {
				t.Fatal(err)
			}
		},
		RollCommit: func(_, _, _ string, _ bool, _ string) (int, error) {
			rolled = true
			return 0, nil
		},
	}
	if status, err := Roll(root, live, true, "", deps); status != 0 || err != nil || !rolled {
		t.Fatalf("Roll = (%d, %v), rolled=%v; want a roll with module verification", status, err, rolled)
	}
}

func TestFailedRollRecordsTheCommitAndFailingStep(t *testing.T) {
	work := t.TempDir()
	root, live, git := setupRollFixture(t, work, "broken view source\n")
	commit := git("rev-parse", "HEAD")

	_, err := Roll(root, live, true, "", &Deps{Stdout: io.Discard, Stderr: io.Discard})
	var rf *RollFailedError
	if !errors.As(err, &rf) {
		t.Fatalf("expected RollFailedError, got %v", err)
	}

	recorded := providersOf(t).recorded(t)
	if len(recorded) != 1 || recorded[0]["commit"] != commit {
		t.Fatalf("roll-failed invocations = %v, want one for %s", recorded, commit)
	}
	if recorded[0]["step"] != "build tillr-view" {
		t.Fatalf("step = %q, want 'build tillr-view'", recorded[0]["step"])
	}
	if _, statErr := os.Stat(filepath.Join(filepath.Dir(live), Rolled)); !os.IsNotExist(statErr) {
		t.Fatalf("expected rolled stamp not to exist, err=%v", statErr)
	}
}

func TestGreenPointerProvesEverySuiteAndAGatedLandingItsOwn(t *testing.T) {
	work := t.TempDir()
	root, _, git := setupRollFixture(t, work, "")
	first := git("rev-parse", "HEAD")

	if got := Evidence(root, first, nil); len(got) != 0 || got == nil {
		t.Fatalf("expected empty non-nil Evidence before green ref, got %v", got)
	}
	git("update-ref", "refs/tillr/green", first)
	if got := Evidence(root, first, nil); got != nil {
		t.Fatalf("expected nil Evidence when green ref points at commit, got %v", got)
	}

	if err := os.WriteFile(filepath.Join(root, "tools", "tillr-drain", "main.go"), []byte("package main\nfunc main() { _ = 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("commit", "-qam", "next")
	tip := git("rev-parse", "HEAD")
	if got := Evidence(root, tip, nil); len(got) != 0 || got == nil {
		t.Fatalf("expected empty non-nil Evidence for commit ahead of green, got %v", got)
	}

	store := filepath.Join(root, ".tillr", "state.db")
	if got := GatedModules(root, tip, store, nil); len(got) != 0 {
		t.Fatalf("expected empty GatedModules before landing row, got %v", got)
	}
	tree := git("rev-parse", tip+"^{tree}")
	providersOf(t).setProof(t, tip, tree, tree)
	got := GatedModules(root, tip, store, nil)
	if !reflect.DeepEqual(got, map[string]bool{"tillr-drain": true}) {
		t.Fatalf("GatedModules = %v, want map[tillr-drain:true]", got)
	}
}

func TestReportRefusesMismatchedDigestAndRefusedAnswer(t *testing.T) {
	live := t.TempDir()
	path := filepath.Join(live, "tillr-view")
	if err := os.WriteFile(path, []byte("live"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := map[string]BuildFact{"view": {Revision: "first"}}
	newFacts := map[string]BuildFact{"view": {Revision: "second", Digest: "incorrect"}}

	var out bytes.Buffer
	status, err := Report(old, newFacts, map[string]string{"view": "already-current"}, []string{"view"}, live, &out)
	if err != nil || status != 1 {
		t.Fatalf("expected status=1 err=nil, got status=%d err=%v", status, err)
	}
	wantLine := "view: old=first new=second answer=already-current; part does not run from the live directory\n"
	if out.String() != wantLine {
		t.Fatalf("output = %q, want %q", out.String(), wantLine)
	}

	d, err := Digest(path)
	if err != nil {
		t.Fatal(err)
	}
	newFacts["view"] = BuildFact{Revision: "second", Digest: d}

	out.Reset()
	status, err = Report(old, newFacts, map[string]string{"view": "restarted"}, []string{"view"}, live, &out)
	if err != nil || status != 0 {
		t.Fatalf("expected status=0 err=nil, got status=%d err=%v", status, err)
	}

	out.Reset()
	status, err = Report(old, newFacts, map[string]string{"view": "refused"}, []string{"view"}, live, &out)
	if err != nil || status != 1 {
		t.Fatalf("expected status=1 err=nil for refused, got status=%d err=%v", status, err)
	}
}

func TestTestCommitShardsChangedToolsGate(t *testing.T) {
	work := t.TempDir()
	root, _, git := setupRollFixture(t, work, "")
	base := git("rev-parse", "HEAD")

	gateDir := filepath.Join(root, "tools", "gate")
	if err := os.MkdirAll(gateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gateDir, "go.mod"), []byte("module example.invalid/gate\n\ngo 1.23\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gateDir, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "tools/gate")
	git("commit", "-qm", "add tools/gate")
	tip := git("rev-parse", "HEAD")

	var sharded [][]string
	deps := &Deps{
		Stdout: io.Discard,
		Stderr: io.Discard,
		Run: func(args []string, opts RunOpts) (CmdResult, error) {
			if len(args) >= 2 && filepath.Base(args[0]) == "tillr-gate" && args[1] == "shards" {
				sharded = append(sharded, append([]string(nil), args...))
				return CmdResult{}, nil
			}
			return Run(args, opts, nil)
		},
	}
	old := map[string]BuildFact{
		"drain": {Role: "drain", Revision: base},
		"view":  {Role: "view", Revision: base},
	}
	if err := TestCommit(root, root, work, tip, filepath.Join(root, ".tillr", "state.db"), old, nil, deps); err != nil {
		t.Fatalf("TestCommit failed: %v", err)
	}
	if len(sharded) != 1 {
		t.Fatalf("expected 1 sharded test run, got %d: %v", len(sharded), sharded)
	}
	if filepath.Base(sharded[0][0]) != "tillr-gate" || sharded[0][2] != "tools/gate" {
		t.Fatalf("unexpected sharded command: %v", sharded[0])
	}
}

func TestRollBroaderVerificationEmitsDiagnosticLines(t *testing.T) {
	root := t.TempDir()
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-q")
	runGit("config", "user.name", "Test")
	runGit("config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "README.md")
	runGit("commit", "-qm", "init")
	tip := runGit("rev-parse", "HEAD")

	var stderr bytes.Buffer
	deps := &Deps{Stdout: io.Discard, Stderr: &stderr}

	if got := Evidence(root, tip, deps); got == nil || len(got) != 0 {
		t.Fatalf("Evidence = %v, want empty non-nil map", got)
	}
	if !strings.Contains(stderr.String(), "refs/tillr/green") || !strings.Contains(stderr.String(), "checking modules individually") {
		t.Fatalf("Evidence stderr = %q, want green ref diagnostic", stderr.String())
	}

	stderr.Reset()
	if got := GatedModules(root, tip, filepath.Join(root, "missing.db"), deps); len(got) != 0 {
		t.Fatalf("GatedModules = %v, want empty map", got)
	}
	if !strings.Contains(stderr.String(), "skipping gated-module proof credit") {
		t.Fatalf("GatedModules stderr = %q, want gated-module diagnostic", stderr.String())
	}

	stderr.Reset()
	work := t.TempDir()
	if err := TestCommit(root, root, work, tip, filepath.Join(root, "missing.db"), map[string]BuildFact{}, nil, deps); err != nil {
		t.Fatalf("TestCommit: %v", err)
	}
	if !strings.Contains(stderr.String(), "revision unknown or modified") || !strings.Contains(stderr.String(), "testing all unproved modules") {
		t.Fatalf("TestCommit stderr = %q, want unknown-revision diagnostic", stderr.String())
	}
}

func TestRollBuildsSmokesAndInstallsTillrAudit(t *testing.T) {
	work := t.TempDir()
	root, live, git := setupRollFixture(t, work, "")
	distDir := filepath.Join(root, "tools", "tillr-view", "web", "dist")
	if err := os.MkdirAll(distDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(distDir, "index.html"), []byte("<html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	auditMain := filepath.Join(root, "tools", "tillr", "cmd", "tillr-audit", "main.go")
	auditSrc := `package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--help" {
		fmt.Println("usage: tillr-audit")
		return
	}
	os.Exit(2)
}
`
	if err := os.WriteFile(auditMain, []byte(auditSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "tools/tillr-view/web/dist/index.html", "tools/tillr/cmd/tillr-audit/main.go")
	git("commit", "-qm", "add tillr-audit help")
	commitA := git("rev-parse", "HEAD")
	providersOf(t).setBuilds(t, map[string]string{"drain": commitA, "view": commitA})

	var steps []string
	var buildCall []string
	var smokeCall []string
	deps := &Deps{
		Stdout: io.Discard,
		Stderr: io.Discard,
		Stepped: func(step string, fn func() error) error {
			steps = append(steps, step)
			return Stepped(step, fn)
		},
		Run: func(args []string, opts RunOpts) (CmdResult, error) {
			if len(args) >= 2 && args[0] == "go" && args[1] == "build" && strings.HasSuffix(opts.Dir, filepath.Join("tools", "tillr")) {
				buildCall = append([]string(nil), args...)
			}
			if len(args) == 2 && filepath.Base(args[0]) == "tillr-audit" && args[1] == "--help" {
				smokeCall = append([]string(nil), args...)
			}
			return Run(args, opts, nil)
		},
	}

	status, err := Roll(root, live, true, commitA, deps)
	if err != nil || status != 0 {
		t.Fatalf("Roll failed: status=%d err=%v", status, err)
	}
	if len(buildCall) == 0 || buildCall[len(buildCall)-1] != "./cmd/tillr-audit" {
		t.Fatalf("expected go build for ./cmd/tillr-audit, got %v", buildCall)
	}
	if len(smokeCall) != 2 || smokeCall[1] != "--help" {
		t.Fatalf("expected tillr-audit --help smoke check, got %v", smokeCall)
	}
	var sawBuild, sawSmoke bool
	for _, step := range steps {
		if step == "build tillr-audit" {
			sawBuild = true
		}
		if step == "smoke tillr-audit" {
			sawSmoke = true
		}
	}
	if !sawBuild || !sawSmoke {
		t.Fatalf("expected build and smoke steps for tillr-audit, got %v", steps)
	}

	installedAudit := filepath.Join(live, "tillr-audit")
	helpOut, err := exec.Command(installedAudit, "--help").CombinedOutput()
	if err != nil || !strings.Contains(string(helpOut), "usage: tillr-audit") {
		t.Fatalf("installed tillr-audit --help failed: err=%v out=%q", err, string(helpOut))
	}

	// Failing smoke-check for tillr-audit preserves the previously installed binary.
	failingSrc := `package main

import "os"

func main() { os.Exit(1) }
`
	if err := os.WriteFile(auditMain, []byte(failingSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	git("commit", "-qam", "break tillr-audit smoke")
	commitB := git("rev-parse", "HEAD")

	status, err = Roll(root, live, true, commitB, deps)
	if err == nil || status == 0 {
		t.Fatalf("expected Roll to fail on broken tillr-audit smoke, got status=%d err=%v", status, err)
	}
	var rf *RollFailedError
	if !errors.As(err, &rf) || rf.Step != "smoke tillr-audit" {
		t.Fatalf("expected RollFailedError at 'smoke tillr-audit', got %v", err)
	}
	helpOut, err = exec.Command(installedAudit, "--help").CombinedOutput()
	if err != nil || !strings.Contains(string(helpOut), "usage: tillr-audit") {
		t.Fatalf("live tillr-audit was overwritten after smoke failure: err=%v out=%q", err, string(helpOut))
	}
}

func TestRollInstallsTillrBridgeAndFlapboardAdapter(t *testing.T) {
	work := t.TempDir()
	root, live, git := setupRollFixture(t, work, "")
	distDir := filepath.Join(root, "tools", "tillr-view", "web", "dist")
	if err := os.MkdirAll(distDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(distDir, "index.html"), []byte("<html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "tools/tillr-view/web/dist/index.html")
	git("commit", "-qm", "add view dist")
	commit := git("rev-parse", "HEAD")
	providersOf(t).setBuilds(t, map[string]string{"drain": commit, "view": commit})

	var steps []string
	deps := &Deps{
		Stdout: io.Discard,
		Stderr: io.Discard,
		Stepped: func(step string, fn func() error) error {
			steps = append(steps, step)
			return Stepped(step, fn)
		},
		Run: func(args []string, opts RunOpts) (CmdResult, error) {
			return Run(args, opts, nil)
		},
	}

	status, err := Roll(root, live, true, commit, deps)
	if err != nil || status != 0 {
		t.Fatalf("Roll failed: status=%d err=%v steps=%v", status, err, steps)
	}
	for _, want := range []string{"build tillr-bridge", "smoke tillr-bridge", "build tillr-bridge-flapboard", "smoke tillr-bridge-flapboard"} {
		found := false
		for _, step := range steps {
			found = found || step == want
		}
		if !found {
			t.Fatalf("expected step %q, got %v", want, steps)
		}
	}
	for _, name := range []string{"tillr-bridge", "tillr-bridge-flapboard"} {
		bin := filepath.Join(live, name)
		if info, err := os.Stat(bin); err != nil || info.IsDir() {
			t.Fatalf("roll did not install %s beside the other binaries: err=%v", name, err)
		}
		if out, err := exec.Command(bin, "--help").CombinedOutput(); err != nil {
			t.Fatalf("installed %s --help failed: err=%v out=%q", name, err, string(out))
		}
	}
}

func scenarioPipe(t *testing.T) (string, <-chan *os.File) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "scenario.pipe")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	writer := make(chan *os.File, 1)
	go func() {
		f, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			writer <- nil
			return
		}
		writer <- f
	}()
	return path, writer
}

func TestScenarioWatchStopsAStallAndRetainsNamedEvidence(t *testing.T) {
	ready, readyWriter := scenarioPipe(t)
	block, _ := scenarioPipe(t)
	ticks := make(chan time.Time, scenarioSilentSamples+1)
	for i := 0; i < scenarioSilentSamples+1; i++ {
		ticks <- time.Now()
	}
	var synchronized *os.File
	sources := &stallwatch.Sources{
		Ticks: func() (<-chan time.Time, func()) { return ticks, func() {} },
		Sample: func(_ int, log *os.File) (stallwatch.Sample, error) {
			if synchronized == nil {
				synchronized = <-readyWriter
				if synchronized == nil {
					return stallwatch.Sample{}, fmt.Errorf("open readiness pipe")
				}
				_, _ = fmt.Fprintln(synchronized, "ready")
				_ = synchronized.Close()
			}
			body, err := os.ReadFile(log.Name())
			if err != nil || !strings.Contains(string(body), "retained drain log for blocked case") {
				return stallwatch.Sample{}, fmt.Errorf("child did not retain its drain log: %w", err)
			}
			return stallwatch.Sample{CPUTimeNS: 1}, nil
		},
	}
	result, state, err := runScenarioCommand([]string{
		"sh", "-c", `echo '=== RUN   TestScenarioConflictRepair/blocked'; echo 'retained drain log for blocked case'; read ignored < "$1"; exec cat "$2"`, "sh", ready, block,
	}, RunOpts{}, t.TempDir(), sources, &Deps{Stdout: io.Discard})
	if err == nil || !state.Stalled() {
		t.Fatalf("stall result = state %+v, err %v, want progress watchdog refusal", state, err)
	}
	if !strings.Contains(result.Stdout, "=== RUN   TestScenarioConflictRepair/blocked") ||
		!strings.Contains(result.Stdout, "retained drain log for blocked case") {
		t.Fatalf("stall output lost retained case evidence:\n%s", result.Stdout)
	}
	detail := scenarioFailureDetail(result.Stdout, FailureDetail(err), state.Stalled())
	for _, want := range []string{
		"scenario stalled: no output or process CPU progress for 15m",
		"running tests: TestScenarioConflictRepair/blocked",
		"scenario output:",
		"retained drain log for blocked case",
	} {
		if !strings.Contains(detail, want) {
			t.Errorf("stall refusal missing %q:\n%s", want, detail)
		}
	}
}

func TestScenarioWatchLetsQuietParallelBackendsOutliveSharedBudget(t *testing.T) {
	pipeA, writerA := scenarioPipe(t)
	pipeB, writerB := scenarioPipe(t)
	ticks := make(chan time.Time, stallwatch.SilentSamples+5)
	for i := 0; i < stallwatch.SilentSamples+5; i++ {
		ticks <- time.Now()
	}
	var openedA, openedB *os.File
	var samples int
	sources := &stallwatch.Sources{
		Ticks: func() (<-chan time.Time, func()) { return ticks, func() {} },
		Sample: func(_ int, _ *os.File) (stallwatch.Sample, error) {
			if openedA == nil {
				openedA = <-writerA
				openedB = <-writerB
				if openedA == nil || openedB == nil {
					return stallwatch.Sample{}, errors.New("open backend pipes")
				}
			}
			samples++
			if samples == stallwatch.SilentSamples+5 {
				_ = openedA.Close()
				_ = openedB.Close()
			}
			return stallwatch.Sample{CPUTimeNS: 1}, nil
		},
	}
	result, state, err := runScenarioCommand([]string{
		"sh", "-c", `echo '=== RUN   TestScenarioPieces/parallel'; cat "$1" & cat "$2" & wait; echo '--- PASS: TestScenarioPieces/parallel (0.20s)'`, "sh", pipeA, pipeB,
	}, RunOpts{}, t.TempDir(), sources, &Deps{Stdout: io.Discard})
	if err != nil || state.Stalled() {
		t.Fatalf("quiet healthy parallel backends were refused: state %+v, err %v\n%s", state, err, result.Stdout)
	}
	if samples <= stallwatch.SilentSamples {
		t.Fatalf("quiet sample count = %d, want more than shared threshold %d", samples, stallwatch.SilentSamples)
	}
	if samples >= scenarioSilentSamples {
		t.Fatalf("quiet parallel case unexpectedly reached scenario threshold %d", scenarioSilentSamples)
	}
}

func TestScenarioWatchRefusesWhenAccountingBecomesUnavailable(t *testing.T) {
	ready, readyWriter := scenarioPipe(t)
	block, _ := scenarioPipe(t)
	sources := &stallwatch.Sources{
		Sample: func(_ int, log *os.File) (stallwatch.Sample, error) {
			writer := <-readyWriter
			if writer == nil {
				return stallwatch.Sample{}, fmt.Errorf("open readiness pipe")
			}
			_, _ = fmt.Fprintln(writer, "ready")
			_ = writer.Close()
			body, err := os.ReadFile(log.Name())
			if err != nil || !strings.Contains(string(body), "retained output before accounting loss") {
				return stallwatch.Sample{}, fmt.Errorf("child output was not retained: %w", err)
			}
			return stallwatch.Sample{}, errors.New("process accounting disappeared")
		},
	}
	result, state, err := runScenarioCommand([]string{
		"sh", "-c", `echo '=== RUN   TestScenarioPieces/accounting-loss'; echo 'retained output before accounting loss'; read ignored < "$1"; exec cat "$2"`, "sh", ready, block,
	}, RunOpts{}, t.TempDir(), sources, &Deps{Stdout: io.Discard})
	if err == nil || !strings.Contains(state.Unavailable, "process accounting disappeared") {
		t.Fatalf("accounting loss result = state %+v, err %v; want unavailable refusal", state, err)
	}
	if state.Stalled() {
		t.Fatalf("accounting loss misreported as a silent-process stall: %+v", state)
	}
	if !strings.Contains(result.Stdout, "retained output before accounting loss") {
		t.Fatalf("accounting refusal lost output:\n%s", result.Stdout)
	}
	detail := scenarioFailureDetail(result.Stdout, FailureDetail(err), state.Stalled())
	for _, want := range []string{"watchdog unavailable: process accounting disappeared", "running tests: TestScenarioPieces/accounting-loss", "retained output before accounting loss"} {
		if !strings.Contains(detail, want) {
			t.Errorf("accounting refusal missing %q:\n%s", want, detail)
		}
	}
}

func TestScenarioFailureDetailIgnoresMalformedStatus(t *testing.T) {
	detail := scenarioFailureDetail("=== RUN   TestScenarioPieces/active\n--- FAIL: \u00a0", "original refusal", false)
	for _, want := range []string{"running tests: TestScenarioPieces/active", "original refusal"} {
		if !strings.Contains(detail, want) {
			t.Errorf("malformed status detail missing %q:\n%s", want, detail)
		}
	}
}

func TestRollAndPriorCommitRerollExcludeScenarios(t *testing.T) {
	t.Setenv("TILLR_ROLL_VERIFICATION", "full")
	root, live, git := setupRollFixture(t, t.TempDir(), "")
	base := git("rev-parse", "HEAD")
	write := func(rel, contents string) {
		t.Helper()
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("tools/tillr-view/web/dist/index.html", "<!doctype html>\n")
	write("tools/tillr/go.mod", "module github.com/mschulkind-oss/tillr\n\ngo 1.23\n")
	write("tools/tillr/scenario/scenario_test.go", "package scenario\nimport \"testing\"\nfunc TestScenario(t *testing.T) { t.Fatal(\"scenario must not run\") }\n")
	write("tools/tillr/unit/unit_test.go", "package unit\nimport \"testing\"\nfunc TestUnit(t *testing.T) {}\n")
	git("add", "tools/tillr", "tools/tillr-view/web/dist/index.html")
	git("commit", "-qm", "prior roll target")
	prior := git("rev-parse", "HEAD")
	write("tools/tillr/unit/unit_test.go", "package unit\nimport \"testing\"\nfunc TestUpdated(t *testing.T) {}\n")
	git("commit", "-qam", "new roll target")
	tip := git("rev-parse", "HEAD")
	write(".tillr/state.db", "")
	if err := SaveProofCache(live, ProofCache{sharedTillrModule: {
		FailedTests: []FailedTest{{Package: "github.com/mschulkind-oss/tillr/scenario", Test: "TestScenario"}},
	}}); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var sharedRuns, scenarioRuns, admissions int
	deps := &Deps{
		Stdout: io.Discard,
		Stderr: io.Discard,
		Run: func(args []string, opts RunOpts) (CmdResult, error) {
			if len(args) >= 6 && args[0] == "go" && args[1] == "test" && args[5] == "./scenario" {
				if got := flagValue(args, "-timeout"); got != scenarioGoTimeout {
					t.Errorf("scenario timeout = %q, want %q", got, scenarioGoTimeout)
				}
				mu.Lock()
				scenarioRuns++
				mu.Unlock()
				return CmdResult{}, nil
			}
			if len(args) >= 2 && args[1] == "scenario-admitted" {
				mu.Lock()
				admissions++
				mu.Unlock()
				return CmdResult{}, nil
			}
			if len(args) >= 2 && args[0] == "go" && args[1] == "build" && filepath.Base(flagValue(args, "-o")) == "tillr-gate-roll-units" {
				if opts.Dir != filepath.Join(root, "tools/tillr-gate") {
					t.Errorf("shared module gate built from %s, want roller checkout %s", opts.Dir, root)
				}
			}
			if len(args) >= 3 && args[1] == "shards" {
				if args[2] == "tools/tillr" {
					if got := flagValue(args, "--exclude-package"); got != "github.com/mschulkind-oss/tillr/scenario" {
						t.Errorf("shared module shards exclude %q", got)
					}
					if filepath.Base(args[0]) != "tillr-gate-roll-units" || opts.Dir == root {
						t.Errorf("wrong shared module verifier or candidate checkout: %v (cwd %s)", args, opts.Dir)
					}
					mu.Lock()
					sharedRuns++
					mu.Unlock()
				}
				return CmdResult{}, nil
			}
			return Run(args, opts, nil)
		},
	}
	for _, tc := range []struct{ running, target string }{{base, ""}, {tip, prior}} {
		providersOf(t).setBuilds(t, map[string]string{"drain": tc.running, "view": tc.running})
		if status, err := Roll(root, live, true, tc.target, deps); status != 0 || err != nil {
			t.Fatalf("Roll(%q) = %d, %v", tc.target, status, err)
		}
		want := tc.target
		if want == "" {
			want = tip
		}
		out, err := exec.Command("go", "version", "-m", filepath.Join(live, DrainProgram)).CombinedOutput()
		if err != nil || !strings.Contains(string(out), "vcs.revision="+want) {
			t.Fatalf("installed revision: want %s, got %s (%v)", want, out, err)
		}
		if proof := LoadRollProof(live); proof == nil || proof.TestsByModule[sharedTillrModule] != 1 {
			t.Fatalf("roll proof must count the unit test and not the scenario: %+v", proof)
		}
	}
	if sharedRuns != 2 {
		t.Fatalf("shared module verification ran %d times, want one per roll", sharedRuns)
	}
	if scenarioRuns != 2 || admissions != 2 {
		t.Fatalf("scenario admission ran %d times and recorded %d admissions, want two of each", scenarioRuns, admissions)
	}
}
