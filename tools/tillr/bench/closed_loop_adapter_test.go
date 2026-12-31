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
)

const piUsage = `{"type":"message","message":{"role":"assistant","stopReason":"stop","usage":{"input":10,"output":2,"cacheRead":3,"cacheWrite":4,"totalTokens":19,"cost":{"total":0.125}}}}`

func TestParsePiSessionJSONL(t *testing.T) {
	duplicateEvent := strings.Replace(piUsage, `"type":"message"`, `"type":"message_end"`, 1)
	got, err := ParsePiSessionJSONL(strings.NewReader(strings.Join([]string{piUsage, duplicateEvent, piUsage}, "\n")))
	if err != nil || got.Input != 20 || got.Output != 4 || got.CacheRead != 6 || got.CacheWrite != 8 || got.TotalTokens != 38 || got.CostUSD != 0.25 {
		t.Fatalf("session = %+v, %v", got, err)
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
	r := a.piSeat(t.Context(), t.TempDir(), "github-copilot/mai-code-2", "", "test prompt")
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
			a := ClosedLoopAdapter{Pi: testPi(t, `if [ "$tools" != 'read' ]; then echo pass >value; fi
cat > "$session/run.jsonl" <<'END'
`+piUsage+`
{"type":"message"
END
exit 124
`), ProofCmd: []string{"grep", "-qx", "pass", "value"}}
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
		})
	}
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
	a := ClosedLoopAdapter{Pi: testPi(t, `test "${tools+x}" = ""
test -z "$(ls -A)"
prompt=$(cat)
case "$prompt" in *opaque-identifier*) exit 42;; *example-patch*) ;; *) exit 43;; esac
cat > "$session/review.jsonl" <<'END'
{"type":"message","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"{\"scope\":\"in scope\",\"evidence\":\"sufficient\",\"retained_behavior\":\"verified\"}"}]}}
END
`)}
	in := `{"version":1,"phase":"quality","input":{"review_id":"opaque-identifier","task":{"brief":"brief","fence":"fence"},"rubric":"rubric","patch":"example-patch","proof":"pass"}}`
	var out bytes.Buffer
	if err := a.ServeReviewer(t.Context(), strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	var got ClosedLoopQuality
	if err := DecodeClosedLoopJSON(&out, &got); err != nil || got.ReviewID != "opaque-identifier" || got.Scope != "in scope" || got.Evidence != "sufficient" || got.RetainedBehavior != "verified" {
		t.Fatalf("review = %+v, %v", got, err)
	}
	if err := a.ServeReviewer(t.Context(), strings.NewReader(strings.Replace(in, `"rubric":"rubric"`, `"rubric":"rubric","enabled":true`, 1)), &out); err == nil {
		t.Fatal("review admitted an arm label")
	}
}
