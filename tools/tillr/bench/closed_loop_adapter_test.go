package bench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const piUsage = `{"type":"message","message":{"role":"assistant","stopReason":"stop","usage":{"input":10,"output":2,"cacheRead":3,"cacheWrite":4,"totalTokens":19,"cost":{"total":0.125}}}}`

func TestParsePiSessionJSONL(t *testing.T) {
	duplicateEvent := strings.Replace(piUsage, `"type":"message"`, `"type":"message_end"`, 1)
	got, err := ParsePiSessionJSONL(strings.NewReader(strings.Join([]string{piUsage, duplicateEvent, piUsage}, "\n")))
	if err != nil || got.Input != 20 || got.Output != 4 || got.CacheRead != 6 || got.CacheWrite != 8 || got.TotalTokens != 38 || got.CostUSD != 0.25 {
		t.Fatalf("session = %+v, %v", got, err)
	}
}

func TestParsePiSessionJSONLMessageShapes(t *testing.T) {
	const transcript = `{"type":"session","version":3,"id":"session-1"}
{"type":"model_change","provider":"github-copilot","modelId":"test-model"}
{"type":"thinking_level_change","thinkingLevel":"low"}
{"type":"message","message":{"role":"system","content":"System instructions"}}
{"type":"message","message":{"role":"user","content":"Read the file"}}
{"type":"message","message":{"role":"assistant","content":[{"type":"thinking","thinking":"Private thought"},{"type":"text","text":"Reading "},{"type":"toolCall","id":"call-1","name":"read","arguments":{"path":"file.txt"}},{"type":"text","text":"the file"}],"stopReason":"toolUse","usage":{"input":10,"output":2,"cacheRead":3,"cacheWrite":4,"totalTokens":19,"cost":{"total":0.125}}}}
{"type":"message","message":{"role":"toolResult","toolCallId":"call-1","content":[{"type":"text","text":"File contents"}],"isError":false}}
{"type":"custom","customType":"metadata","data":{}}
`
	const plain = `{"type":"message","message":{"role":"assistant","content":"Done","stopReason":"stop","usage":{"input":1,"output":1,"totalTokens":2,"cost":{"total":0.125}}}}`
	const providerError = `{"type":"message","message":{"role":"assistant","content":[],"stopReason":"error","errorMessage":"HTTP 400","usage":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"totalTokens":0,"cost":{"total":0}}}}`
	for _, tc := range []struct {
		name, suffix, text, stopReason string
		tokens                         int64
		cost                           float64
		wantErr                        error
	}{
		{"blocks", "", "Reading the file", "toolUse", 19, 0.125, nil},
		{"plain string", plain, "Done", "stop", 21, 0.25, nil},
		{"provider error", providerError, "", "error", 19, 0.125, ErrPiProvider},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParsePiSessionJSONL(strings.NewReader(transcript + tc.suffix))
			if !errors.Is(err, tc.wantErr) || got.Text != tc.text || got.StopReason != tc.stopReason ||
				got.TotalTokens != tc.tokens || got.CostUSD != tc.cost || got.incomplete != (tc.wantErr != nil) {
				t.Fatalf("session = %+v, %v; want text %q, stop reason %q, %d tokens, cost %g, error %v",
					got, err, tc.text, tc.stopReason, tc.tokens, tc.cost, tc.wantErr)
			}
		})
	}
}

func TestExtractStructuredAction(t *testing.T) {
	exact, err := os.ReadFile("testdata/run-9-question.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, text, want string }{
		{"pure", `{"action":"done"}`, `"done"`},
		{"run-9", string(exact), `"question"`},
		{"malformed", "Prose\n```json\n{\"action\":}\n```", ""},
		{"conflicting", "```json\n{\"action\":\"done\"}\n```\n```json\n{\"action\":\"split\"}\n```", ""},
		{"duplicate key", `{"action":"done","action":"split"}`, ""},
		{"empty", `{}`, ""},
		{"unfinished", "```json\n{\"action\":\"done\"}", ""},
		{"prose_trailing_bare_json", "Inspected the squash implementation and likely coverage...\n\nBaseline proof: missing.\n\n{\"action\":\"spike\",\"summary\":\"The multi-commit bug is in squashMessageAndDate.\"}", `"spike"`},
		{"prose_trailing_bare_json_with_garbage", "Prose\n{\"action\":\"spike\",\"summary\":\"Investigate\"} trailing", ""},
		{"prose_multiple_bare_json_conflicting", "Prose\n{\"action\":\"done\"}\n{\"action\":\"split\"}", ""},
		{"prose_trailing_bare_json_multiline", "Prose\n{\n\"action\":\"spike\",\n\"details\":\n{\"summary\":\"Investigate\"}\n}\n  ", `"spike"`},
		{"prose_trailing_bare_json_duplicate_key", "Prose\n{\"action\":\"done\",\"action\":\"split\"}", ""},
		{"prose_trailing_bare_json_inside_unfinished_other_fence", "Prose\n```text\n{\"action\":\"done\"}", ""},
		{"conflicting_fences_with_trailing_bare_json", "```json\n{\"action\":\"done\"}\n```\n```json\n{\"action\":\"split\"}\n```\n{\"action\":\"spike\"}", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obj, err := ExtractStructuredAction(tc.text)
			if tc.want == "" {
				if err == nil || obj != nil {
					t.Fatalf("did not explicitly refuse: %v, %v", obj, err)
				}
				return
			}
			if err != nil || string(obj["action"]) != tc.want {
				t.Fatalf("action = %v, %v", obj, err)
			}
		})
	}
}

func testPi(t *testing.T, script string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "pi")
	script = `#!/bin/sh
set -eu
while [ "$#" -gt 0 ]; do
 case "$1" in --session-dir) session=$2; shift;; --tools) tools=$2; shift;; esac
 shift
done
` + script
	if err := os.WriteFile(file, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestClosedLoopCommandAdapterEnvironment(t *testing.T) {
	t.Setenv("TILLR_BENCH_ARCHIVE_DIR", "/test/archive")
	t.Setenv("TILLR_BENCH_PROOF_CMD", `["go","test","./..."]`)
	t.Setenv("TILLR_BENCH_MODEL_TRICKY", "test-model")
	t.Setenv("TILLR_STORE", "/test/store")
	t.Setenv("TILLR_ROOT", "/test/root")
	t.Setenv("TILLR_NON_LANDING", "0")
	adapter := testPi(t, `cat >/dev/null
test "${TILLR_BENCH_ARCHIVE_DIR:-}" = /test/archive || exit 11
test "${TILLR_BENCH_PROOF_CMD:-}" = '["go","test","./..."]' || exit 12
test "${TILLR_BENCH_MODEL_TRICKY:-}" = test-model || exit 13
test "${TILLR_STORE+x}${TILLR_ROOT+x}" = "" || exit 14
test "${TILLR_NON_LANDING:-}" = 1 || exit 15
printf '%s\n' '{}'
`)
	var out struct{}
	if err := closedLoopCommand(adapter)(t.Context(), "run", nil, &out); err != nil {
		t.Fatalf("adapter environment check failed: %v", err)
	}
}

func TestPiSeatProviderErrorWithExitZero(t *testing.T) {
	fixture, err := filepath.Abs("testdata/mai-http-400.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PI_ERROR_FIXTURE", fixture)
	t.Setenv("PI_CACHE_RETENTION", "long")
	a := ClosedLoopAdapter{Pi: testPi(t, `test "${PI_CACHE_RETENTION+x}" = ""
cp "$PI_ERROR_FIXTURE" "$session/provider.jsonl"
exit 0
`)}
	r := a.piSeat(t.Context(), t.TempDir(), "github-copilot/mai-code-2", "", "test prompt", "")
	if !errors.Is(r.err, ErrPiProvider) || r.timedOut || r.session.StopReason != "error" {
		t.Fatalf("provider failure = %+v", r)
	}
}

func TestClosedLoopRunnerRetainsTimedOutSeatEvidence(t *testing.T) {
	for _, design := range []bool{false, true} {
		name := "build"
		if design {
			name = "design"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			ctx := t.Context()
			mustGit := func(args ...string) {
				t.Helper()
				if _, err := git(ctx, dir, nil, nil, args...); err != nil {
					t.Fatal(err)
				}
			}
			mustGit("init", "-q")
			if err := os.WriteFile(filepath.Join(dir, "value"), []byte("fail\n"), 0600); err != nil {
				t.Fatal(err)
			}
			mustGit("add", "value")
			mustGit("-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-qm", "base")
			a := ClosedLoopAdapter{Pi: testPi(t, `if [ "$tools" = 'read,bash,edit,write' ]; then echo pass >value; fi
cat > "$session/run.jsonl" <<'END'
`+piUsage+`
{"type":"message"
END
exit 124
`), ProofCmd: []string{"grep", "-qx", "pass", "value"}, archiveDir: t.TempDir()}
			in := ClosedLoopRunInput{RunID: "run-1", Root: ReplayRoot{Worktree: dir}, Model: "test/model", Limits: ClosedLoopLimits{TimeoutMS: 10000, MaxAttempts: 2, MaxTokens: 100}, Task: ClosedLoopTask{Fence: "value"}, Switch: "rung-ladder"}
			if design {
				in.Switch = "designer-tool-limits"
				in.Enabled = true
			}
			input, err := json.Marshal(in)
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			err = a.ServeRunner(ctx, strings.NewReader(`{"version":1,"phase":"run","input":`+string(input)+`}`), &out)
			if err != nil {
				t.Fatal(err)
			}
			var obs ClosedLoopObservation
			if err := DecodeClosedLoopJSON(&out, &obs); err != nil {
				t.Fatal(err)
			}
			if !obs.SeatTimeout || obs.Usage.Status != "partial" || obs.Usage.Tokens == nil || *obs.Usage.Tokens != 19 || obs.Usage.CostUSD == nil || *obs.Usage.CostUSD != 0.125 || obs.ChangedPlanMS != nil || obs.Converged || obs.InvalidOutput {
				t.Fatalf("observation = %+v", obs)
			}
			if design && (obs.Proof != "missing" || *obs.Attempts != 0) || !design && (obs.Proof != "pass" || *obs.Attempts != 1) {
				t.Fatalf("timed-out %s observation = %+v", name, obs)
			}
			step := filepath.Join(a.archiveDir, in.RunID, "01-"+name)
			assertClosedLoopArtifact(t, step, "session/run.jsonl", `{"type":"message"`+"\n")
			assertClosedLoopArtifact(t, step, "timeline.json", `"timed_out":true`)
			assertClosedLoopArtifact(t, step, "exit", "124\n")
			if !design {
				assertClosedLoopArtifact(t, step, "diff.patch", "+pass\n")
				assertClosedLoopArtifact(t, step, "proof-cmd.json", `"grep"`)
			}
		})
	}
}

func TestClosedLoopRunnerArchivesSeatsAndProof(t *testing.T) {
	root := filepath.Join(t.TempDir(), "archive [literal]")
	t.Setenv("TILLR_BENCH_ARCHIVE_DIR", root)
	t.Setenv("TILLR_BENCH_PI", testPi(t, `cat >/dev/null
if [ -f value ]; then echo pass >value; fi
printf 'raw stdout\n'
printf 'raw stderr\n' >&2
cat > "$session/run.jsonl" <<'END'
`+piUsage+`
{"type":"message","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"{\"action\":\"done\",\"summary\":\"updated value\"}"}]}}
END
`))
	t.Setenv("TILLR_BENCH_PROOF_CMD", `["sh","-c","cat value; echo proof-error >&2; grep -qx pass value"]`)
	a, err := ClosedLoopAdapterFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "value"), []byte("fail\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "value"}, {"-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-qm", "base"}} {
		if _, err := git(t.Context(), dir, nil, nil, args...); err != nil {
			t.Fatal(err)
		}
	}
	in := ClosedLoopRunInput{RunID: "run-archive", Root: ReplayRoot{Worktree: dir}, Model: "test/model", Limits: ClosedLoopLimits{TimeoutMS: 10000, MaxAttempts: 2, MaxTokens: 100}, Task: ClosedLoopTask{Fence: "value"}, Switch: "rung-ladder"}
	serve := func(phase string, input any, output any) {
		t.Helper()
		raw, err := json.Marshal(map[string]any{"version": 1, "phase": phase, "input": input})
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := a.ServeRunner(t.Context(), bytes.NewReader(raw), &out); err != nil {
			t.Fatal(err)
		}
		if err := DecodeClosedLoopJSON(&out, output); err != nil {
			t.Fatal(err)
		}
	}
	var obs ClosedLoopObservation
	serve("run", in, &obs)
	if !obs.Converged || obs.Proof != "pass" {
		t.Fatalf("observation = %+v", obs)
	}
	step := filepath.Join(root, in.RunID, "01-build")
	for name, want := range map[string]string{
		"session/run.jsonl": piUsage,
		"prompt.txt":        "Implement the scoped task",
		"answer.txt":        `{"action":"done","summary":"updated value"}`,
		"stdout.jsonl":      "raw stdout\n",
		"stderr.txt":        "raw stderr\n",
		"exit":              "0\n",
		"timeline.json":     `"timed_out":false`,
		"diff.patch":        "+pass\n",
		"proof-cmd.json":    `"sh","-c"`,
		"proof-stdout.log":  "pass\n",
		"proof-stderr.log":  "proof-error\n",
	} {
		assertClosedLoopArtifact(t, step, name, want)
	}
	var fit ClosedLoopFit
	serve("cold-fit", ColdFitInput{Task: in.Task}, &fit)
	fits, err := os.ReadDir(filepath.Join(root, "cold-fit"))
	if err != nil || len(fits) != 1 {
		t.Fatalf("cold-fit archives = %v, %v", fits, err)
	}
	assertClosedLoopArtifact(t, filepath.Join(root, "cold-fit", fits[0].Name()), "session/run.jsonl", piUsage)
	var survey ClosedLoopSurvey
	serve("survey", ClosedLoopSurveyInput{Run: in, Outcome: obs}, &survey)
	assertClosedLoopArtifact(t, filepath.Join(root, in.RunID, "survey"), "session/run.jsonl", piUsage)
}

func assertClosedLoopArtifact(t *testing.T, dir, name, want string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil || !strings.Contains(string(raw), want) {
		t.Fatalf("%s: got %q, %v; want %q", name, raw, err, want)
	}
}

func TestClosedLoopAdapterSeatCapsFromEnv(t *testing.T) {
	for _, tc := range []struct {
		name, design, build, spike string
		want                       [3]time.Duration
	}{
		{"defaults", "", "", "", [3]time.Duration{180, 180, 90}},
		{"overrides", "15", "27", "9", [3]time.Duration{15, 27, 9}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TILLR_BENCH_DESIGN_TIMEOUT_SEC", tc.design)
			t.Setenv("TILLR_BENCH_BUILD_TIMEOUT_SEC", tc.build)
			t.Setenv("TILLR_BENCH_SPIKE_TIMEOUT_SEC", tc.spike)
			a, err := ClosedLoopAdapterFromEnv()
			if err != nil {
				t.Fatal(err)
			}
			for role, want := range map[string]time.Duration{"design": tc.want[0], "build": tc.want[1], "tricky": tc.want[1], "spike": tc.want[2]} {
				if got := a.seatCap(role); got != want*time.Second {
					t.Errorf("%s cap = %s; want %s", role, got, want*time.Second)
				}
			}
		})
	}
	for _, bad := range []string{"0", "-1", "1.5", "9223372037"} {
		t.Setenv("TILLR_BENCH_SPIKE_TIMEOUT_SEC", bad)
		if _, err := ClosedLoopAdapterFromEnv(); err == nil || !strings.Contains(err.Error(), "TILLR_BENCH_SPIKE_TIMEOUT_SEC") {
			t.Errorf("invalid spike cap %q: %v", bad, err)
		}
	}
}

func TestClosedLoopAdapterProofCapFromEnv(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		want        time.Duration
	}{
		{"default", "", 180 * time.Second},
		{"override", "25", 25 * time.Second},
		{"zero", "0", 0},
		{"negative", "-1", 0},
		{"fractional", "1.5", 0},
		{"overflow", "9223372037", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TILLR_BENCH_PROOF_TIMEOUT_SEC", tc.value)
			a, err := ClosedLoopAdapterFromEnv()
			if tc.want == 0 {
				if err == nil || !strings.Contains(err.Error(), "TILLR_BENCH_PROOF_TIMEOUT_SEC") {
					t.Fatalf("invalid proof cap %q: %v", tc.value, err)
				}
				return
			}
			if got := a.proofCap(); err != nil || got != tc.want {
				t.Fatalf("proof cap = %s, %v; want %s", got, err, tc.want)
			}
		})
	}
}

func TestClosedLoopRunnerReadOnlySeats(t *testing.T) {
	for _, tc := range []struct {
		name, comparison, checkpoint string
		steps                        []string
	}{
		{"spikes", "spikes", "", []string{"01-spike"}},
		{"forced-split checkpoint", "", "forced-split", []string{"01-design"}},
		{"spike checkpoint", "", "spike", []string{"01-spike", "02-design"}},
		{"restricted designer", "designer-tool-limits", "", []string{"01-design"}},
		{"ladder escalation", "rung-ladder", "", []string{"04-design"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if _, err := git(t.Context(), dir, nil, nil, "init", "-q"); err != nil {
				t.Fatal(err)
			}
			if _, err := git(t.Context(), dir, nil, nil, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-qm", "base", "--allow-empty"); err != nil {
				t.Fatal(err)
			}
			a := ClosedLoopAdapter{Pi: testPi(t, `printf '%s\n' "$tools"
case "$(cat)" in
 *'Inspect probable fix'*)
 cat > "$session/run.jsonl" <<'END'
`+piUsage+`
{"type":"message","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"{\"action\":\"split\",\"summary\":\"Preserve existing behavior\",\"slice\":\"Fix only the sentinel\"}"}]}}
END
 ;;
 *)
 cat > "$session/run.jsonl" <<'END'
`+piUsage+`
{"type":"message","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"{\"action\":\"done\",\"summary\":\"Done\"}"}]}}
END
 ;;
esac
`), ProofCmd: []string{"true"}, archiveDir: t.TempDir()}
			in := ClosedLoopRunInput{RunID: "run-1", Root: ReplayRoot{Worktree: dir}, Model: "test/model", Limits: ClosedLoopLimits{TimeoutMS: 10000, MaxAttempts: 3, MaxTokens: 200}, Task: ClosedLoopTask{Fence: "value"}, Switch: tc.comparison, Enabled: true}
			if tc.checkpoint != "" {
				in.Root.Checkpoint = &CheckpointState{Case1Checkpoint: Case1Checkpoint{Kind: tc.checkpoint}}
			}
			obs, err := a.run(t.Context(), in)
			if err != nil || obs.InvalidOutput || obs.SeatTimeout {
				t.Fatalf("observation = %+v, %v", obs, err)
			}
			root := filepath.Join(a.archiveDir, in.RunID)
			for _, step := range tc.steps {
				raw, err := os.ReadFile(filepath.Join(root, step, "stdout.jsonl"))
				if err != nil || string(raw) != "read,grep,find,ls\n" {
					t.Errorf("%s tools = %q, %v; want read,grep,find,ls", step, raw, err)
				}
			}
			if tc.checkpoint == "spike" {
				step := filepath.Join(root, "02-design")
				assertClosedLoopArtifact(t, step, "prompt.txt", "Preserve existing behavior")
				assertClosedLoopArtifact(t, step, "prompt.txt", "Fix only the sentinel")
				if obs.Converged || obs.Proof != "missing" || len(obs.Children) != 2 || obs.Children[0].Proof != "pass" || obs.Children[1].Proof != "missing" {
					t.Fatalf("green baseline and an empty child diff must not converge: %+v", obs)
				}
			}
			if tc.comparison == "rung-ladder" {
				for _, step := range []string{"01-build", "02-build", "03-tricky"} {
					assertClosedLoopArtifact(t, filepath.Join(root, step), "prompt.txt", "Run only targeted tests for your changed functions (never full-package go test ./... or unfiltered ./drain)")
				}
			}
		})
	}
}

func TestClosedLoopSpikeBuildChild(t *testing.T) {
	for _, plan := range []string{"done", "split"} {
		t.Run(plan, func(t *testing.T) {
			dir := t.TempDir()
			for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-qm", "base", "--allow-empty"}} {
				if _, err := git(t.Context(), dir, nil, nil, args...); err != nil {
					t.Fatal(err)
				}
			}
			a := ClosedLoopAdapter{Pi: testPi(t, `case "$(cat)" in
 *'Inspect probable fix'*) action=spike; summary='Find sentinel'; slice='' ;;
 *'Use the spike findings'*) action=`+plan+`; summary='Plan available'; slice=',\"slice\":\"Write sentinel\"' ;;
 *'Implement only the child slice:'*'Write sentinel'*) test "$tools" = 'read,bash,edit,write'; echo ready > value; action=done; summary='Edited sentinel'; slice='' ;;
 *) exit 1 ;;
 esac
 cat > "$session/run.jsonl" <<END
`+piUsage+`
{"type":"message","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"{\"action\":\"$action\",\"summary\":\"$summary\"$slice}"}]}}
END
`), ProofCmd: []string{"sh", "-ec", `test "$(cat value)" = ready`}, archiveDir: t.TempDir()}
			in := ClosedLoopRunInput{RunID: "run-1", Root: ReplayRoot{Worktree: dir, Checkpoint: &CheckpointState{Case1Checkpoint: Case1Checkpoint{Kind: "spike"}}}, Model: "test/model", Limits: ClosedLoopLimits{TimeoutMS: 10000, MaxAttempts: 1, MaxTokens: 200}, Task: ClosedLoopTask{Fence: "value"}, Enabled: true}
			obs, err := a.run(t.Context(), in)
			if err != nil || !obs.Converged || obs.Proof != "pass" || len(obs.Children) != 2 || obs.Children[0].Proof != "fail" || obs.Children[1].Proof != "pass" || !validCheckpointChildren(&in.Root.Checkpoint.Case1Checkpoint, obs) {
				t.Fatalf("observation = %+v, %v", obs, err)
			}
			baselineOnly := obs
			baselineOnly.Children = []CheckpointChild{{ID: "child-spike", Kind: "spike", Proof: "pass", Evidence: "baseline-proof-pass"}}
			if validCheckpointChildren(&in.Root.Checkpoint.Case1Checkpoint, baselineOnly) {
				t.Fatal("baseline accepted as implementation proof")
			}
			assertClosedLoopArtifact(t, dir, "value", "ready")
			step := filepath.Join(a.archiveDir, in.RunID, "03-build")
			assertClosedLoopArtifact(t, step, "diff.patch", "+ready")
			assertClosedLoopArtifact(t, step, "proof-cmd.json", "cat value")
		})
	}
}

func TestClosedLoopRunnerProofRejectsBuilderOnlyIgnoredFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("builder-only\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", ".gitignore"}, {"-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-qm", "base"}} {
		if _, err := git(t.Context(), dir, nil, nil, args...); err != nil {
			t.Fatal(err)
		}
	}
	a := ClosedLoopAdapter{Pi: testPi(t, `cat >/dev/null
 echo ready > value
 touch builder-only
 cat > "$session/run.jsonl" <<'END'
`+piUsage+`
{"type":"message","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"{\"action\":\"done\",\"summary\":\"Edited sentinel\"}"}]}}
END
`), ProofCmd: []string{"sh", "-ec", `test "$(cat value)" = ready; echo patch-present; test -f builder-only`}, archiveDir: t.TempDir()}
	in := ClosedLoopRunInput{RunID: "run-1", Root: ReplayRoot{Worktree: dir}, Model: "test/model", Limits: ClosedLoopLimits{TimeoutMS: 10000, MaxAttempts: 1, MaxTokens: 200}, Task: ClosedLoopTask{Fence: "value"}, Switch: "rung-ladder"}
	obs, err := a.run(t.Context(), in)
	if err != nil || obs.Converged || obs.Proof != "fail" || obs.InvalidOutput || obs.SeatTimeout {
		t.Fatalf("builder-only file must not confer proof: %+v, %v", obs, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "builder-only")); err != nil {
		t.Fatalf("builder did not create the ignored file: %v", err)
	}
	step := filepath.Join(a.archiveDir, in.RunID, "01-build")
	assertClosedLoopArtifact(t, step, "diff.patch", "+ready")
	assertClosedLoopArtifact(t, step, "proof-stdout.log", "patch-present")
}

func TestClosedLoopProofCountedReference(t *testing.T) {
	for _, tc := range []struct{ name, events, want string }{
		{"named pass", `{"Action":"pass","Test":"TestProof"}`, "pass"},
		{"cached", "{\"Action\":\"pass\",\"Test\":\"TestProof\"}\n{\"Action\":\"output\",\"Output\":\"ok  \\tproof\\t(cached)\\n\"}", "missing"},
		{"package only", `{"Action":"pass","Package":"test"}`, "missing"},
		{"test failed even with exit zero", `{"Action":"fail","Test":"TestProof"}`, "fail"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := closedLoopProof(context.Background(), t.TempDir(), []string{"printf", "%s", tc.events}, true)
			if got != tc.want || (err != nil) != (tc.want == "missing") {
				t.Fatalf("proof = %s, %v", got, err)
			}
		})
	}
}

func TestClosedLoopReviewerBlindedPacket(t *testing.T) {
	runnerRoot, reviewRoot := t.TempDir(), t.TempDir()
	t.Setenv("TILLR_BENCH_ARCHIVE_DIR", runnerRoot)
	t.Setenv("TILLR_BENCH_REVIEW_ARCHIVE_DIR", reviewRoot)
	t.Setenv("TILLR_BENCH_PI", testPi(t, `test "${tools+x}" = ""
test -z "$(ls -A)"
prompt=$(cat)
case "$prompt" in *opaque-identifier*) exit 42;; *example-patch*) ;; *) exit 43;; esac
cat > "$session/review.jsonl" <<'END'
{"type":"message","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"{\"scope\":\"in scope\",\"evidence\":\"sufficient\",\"retained_behavior\":\"verified\"}"}]}}
END
`))
	a, err := ClosedLoopAdapterFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	in := `{"version":1,"phase":"quality","input":{"review_id":"opaque-identifier","task":{"brief":"brief","fence":"fence"},"rubric":"rubric","patch":"example-patch","proof":"pass"}}`
	var out bytes.Buffer
	if err := a.ServeReviewer(t.Context(), strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	var got ClosedLoopQuality
	if err := DecodeClosedLoopJSON(&out, &got); err != nil || got.ReviewID != "opaque-identifier" || got.Scope != "in scope" || got.Evidence != "sufficient" || got.RetainedBehavior != "verified" {
		t.Fatalf("review = %+v, %v", got, err)
	}
	assertClosedLoopArtifact(t, filepath.Join(reviewRoot, "reviews", got.ReviewID), "session/review.jsonl", "in scope")
	assertClosedLoopArtifact(t, filepath.Join(reviewRoot, "reviews", got.ReviewID), "answer.txt", `"retained_behavior":"verified"`)
	if _, err := os.Stat(filepath.Join(runnerRoot, "reviews")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("review wrote into runner archive or stat failed: %v", err)
	}
	t.Setenv("TILLR_BENCH_REVIEW_ARCHIVE_DIR", "")
	a, err = ClosedLoopAdapterFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := a.ServeReviewer(t.Context(), strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	assertClosedLoopArtifact(t, filepath.Join(runnerRoot, "reviews", got.ReviewID), "session/review.jsonl", "in scope")
	if err := a.ServeReviewer(t.Context(), strings.NewReader(strings.Replace(in, `"rubric":"rubric"`, `"rubric":"rubric","enabled":true`, 1)), &out); err == nil {
		t.Fatal("review admitted an arm label")
	}
}
