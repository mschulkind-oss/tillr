package bench_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/bench"
)

func TestPilotPairedBenchmark(t *testing.T) {
	identity(t)
	r, records := frozen(t, "run-a", nil)
	inputs := filepath.Join(records, "run-a", "inputs")
	digest := strings.TrimSpace(read(t, records, "run-a", "inputs.sha256"))
	manifest := bench.ClosedLoopManifest{
		Version: bench.ClosedLoopVersion, Records: records, ContractID: "design-v1", Contract: "Work within the fence.", Model: "model@2026-01-01",
		RunnerID: strings.Repeat("a", 64), ReviewerID: strings.Repeat("b", 64), Limits: bench.ClosedLoopLimits{TimeoutMS: 2000, MaxAttempts: 2, MaxTokens: 1000},
		SampleRule: "All frozen cases, two repetitions per arm, no replacements", Repetitions: 2, Rubric: "Scope, evidence and retained behavior",
		Cases:       []bench.ClosedLoopCase{{ID: "run-a", Project: "fixture", BaseSHA: r.Base, InputsSHA256: digest, PublicCodes: []string{"ask-1", "wait", "retry", "retry-budget-remains"}}},
		Comparisons: []bench.ClosedLoopComparison{{Switch: "spikes", ControlPolicy: "spikes-off-v1", TreatmentPolicy: "spikes-on-v1"}},
	}
	path := filepath.Join(t.TempDir(), "manifest.json")
	writeJSON := func(value any) {
		t.Helper()
		b, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	writeJSON(manifest)
	// A per-arm input override is not in the protocol and must fail preflight.
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	tampered := bytes.Replace(b, []byte(`"switch":"spikes"`), []byte(`"switch":"spikes","treatment_inputs":"other"`), 1)
	if err := os.WriteFile(path, tampered, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := bench.LoadClosedLoopManifest(ctx, path); err == nil {
		t.Fatal("cross-arm inputs accepted")
	}
	writeJSON(manifest)
	plan, err := bench.LoadClosedLoopManifest(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	// Preflight does not license a later substitution of the frozen brief.
	briefPath := filepath.Join(inputs, "brief.md")
	brief, err := os.ReadFile(briefPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(briefPath, []byte("different task"), 0600); err != nil {
		t.Fatal(err)
	}
	never := func(context.Context, string, any, any) error {
		t.Fatal("adapter called on mismatched inputs")
		return nil
	}
	scratch := t.TempDir()
	if _, err := plan.RunClosedLoop(ctx, scratch, "", never, never); err == nil {
		t.Fatal("accepted modified frozen input")
	}
	if err := os.WriteFile(briefPath, brief, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(records, "run-a", "sealed")); err != nil {
		t.Fatal(err)
	}

	var phases []string
	var stores, worktrees []os.FileInfo
	sessions := map[string]bool{}
	runner := func(_ context.Context, phase string, in, out any) error {
		phases = append(phases, phase)
		switch phase {
		case "cold-fit":
			fit := in.(bench.ColdFitInput)
			if fit.ContractID != manifest.ContractID || fit.Contract != manifest.Contract || fit.Task.Brief != string(brief) {
				t.Fatalf("bad cold fit input: %+v", fit)
			}
			return bench.DecodeClosedLoopJSON(strings.NewReader(`{"fit":"fits design"}`), out)
		case "run":
			input := in.(bench.ClosedLoopRunInput)
			root := input.Root
			if root.BaseSHA != r.Base || input.Task.Brief != string(brief) || input.Switch != "spikes" || input.Model != manifest.Model || input.Limits != manifest.Limits {
				t.Fatalf("unpaired input: %+v", input)
			}
			if got, err := execGit(root.Worktree, "rev-parse", "HEAD"); err != nil || strings.TrimSpace(got) != r.Base {
				t.Fatalf("HEAD: %q, %v", got, err)
			}
			if root.SessionID == "" || sessions[root.SessionID] || strings.TrimSpace(read(t, root.LaneDir, "session-id")) != root.SessionID {
				t.Fatalf("invalid or recycled session: %q", root.SessionID)
			}
			sessions[root.SessionID] = true
			distinct := func(path string, seen *[]os.FileInfo) {
				t.Helper()
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				for _, prior := range *seen {
					if os.SameFile(prior, info) {
						t.Fatalf("reused resource %s", path)
					}
				}
				*seen = append(*seen, info)
			}
			distinct(filepath.Join(root.Dir, ".tillr", "state.db"), &stores)
			distinct(root.Worktree, &worktrees)
			if err := os.WriteFile(filepath.Join(root.Worktree, "new.txt"), []byte("new evidence\n"), 0600); err != nil {
				t.Fatal(err)
			}
			attempts := 1
			o := bench.ClosedLoopObservation{RunID: input.RunID, Attempts: &attempts, Proof: "pass", Converged: true, FirstPass: true}
			switch input.RunID {
			case "run-1":
				return context.DeadlineExceeded
			case "run-2":
				o.RunID = "run-1" // a stale/cross-arm response is invalid
			case "run-3":
				o.Candidates = []bench.ConsultationCandidate{{ID: "ask-1", Kind: "question", Rank: 2, AtMS: 1, Choices: []string{"wait", "retry"}, Decision: "defaulted", BoundedDefault: "retry", DefaultEvidence: "retry-budget-remains"}}
			case "run-4":
				tokens, price := int64(500), 0.01
				o.Usage = bench.Spend{Tokens: &tokens, CostUSD: &price}
			default:
				t.Fatalf("unexpected run %s", input.RunID)
			}
			*out.(*bench.ClosedLoopObservation) = o
			return nil
		case "survey":
			return nil // surveys are optional, separate from observations
		default:
			return fmt.Errorf("unexpected runner phase %s", phase)
		}
	}
	reviewer := func(_ context.Context, phase string, in, out any) error {
		phases = append(phases, phase)
		input := in.(bench.ClosedLoopReviewInput)
		if phase != "quality" || !strings.Contains(input.Patch, "+new evidence") || input.Proof != "pass" || strings.Contains(input.ReviewID, "run-") {
			t.Fatalf("bad blind review input: %+v", input)
		}
		*out.(*bench.ClosedLoopQuality) = bench.ClosedLoopQuality{ReviewID: input.ReviewID, Scope: "within fence", Evidence: "proof passed", RetainedBehavior: "unchanged"}
		return nil
	}
	report, err := plan.RunClosedLoop(ctx, scratch, storeBin(t), runner, reviewer)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(phases, " "); got != "cold-fit run run run run quality quality survey survey survey survey" {
		t.Fatalf("phase order %s", got)
	}
	if len(report.Rows) != 4 || !report.Rows[0].Observation.Timeout || !report.Rows[1].Observation.InvalidOutput || report.Rows[2].Observation.Usage.Tokens != nil || report.Rows[2].Observation.Usage.CostUSD != nil || report.Rows[3].Observation.Usage.Tokens == nil {
		t.Fatalf("missing measurements: %+v", report.Rows)
	}
	for i, row := range report.Rows {
		wantBudget := []string{"indeterminate", "indeterminate", "indeterminate", "within"}[i]
		if row.BudgetStatus != wantBudget {
			t.Errorf("row %d: budget_status = %q, want %q", i, row.BudgetStatus, wantBudget)
		}
		if row.Enabled != (i%2 == 1) || row.Repetition != i/2+1 || row.BaseSHA != r.Base || (row.Quality != nil) != (i >= 2) {
			t.Errorf("row %d: %+v", i, row)
		}
	}
	if len(report.Arms) != 2 || report.Arms[0].FirstPassRate != 0.5 || report.Arms[1].FirstPassRate != 0.5 {
		t.Errorf("first-pass denominators: %+v", report.Arms)
	}
	if len(report.OwnerQueue) != 1 || report.OwnerQueue[0].Candidate.Decision != "defaulted" || report.OwnerQueue[0].Judgment != nil {
		t.Errorf("expected offline candidate: %+v", report.OwnerQueue)
	}
	if left, err := os.ReadDir(scratch); err != nil || len(left) != 0 {
		t.Errorf("disposable roots not cleaned: %v, %v", left, err)
	}
}

func TestClosedLoopBudgetStatus(t *testing.T) {
	identity(t)
	r, records := frozen(t, "run-a", nil)
	cases := []struct {
		name, observation, status, budget string
	}{
		{"measured breach", `"usage":{"status":"measured","tokens":1001,"cost_usd":0.02}`, "completed", "exceeded"},
		{"partial breach after seat timeout", `"usage":{"status":"partial","tokens":1001,"cost_usd":0.02},"seat_timeout":true,"timeout":false`, "completed", "exceeded"},
		{"unknown usage", `"usage":{"status":"unknown"}`, "completed", "indeterminate"},
		{"partial floor at limit", `"usage":{"status":"partial","tokens":1000}`, "completed", "indeterminate"},
		{"exact usage at limit", `"usage":{"status":"measured","tokens":1000}`, "completed", "within"},
		{"reported run timeout", `"usage":{"status":"partial","tokens":1001},"timeout":true`, "timeout", "exceeded"},
		{"invalid usage status", `"usage":{"status":"estimated","tokens":1001}`, "invalid-output", "indeterminate"},
		{"negative usage", `"usage":{"status":"partial","tokens":-1}`, "invalid-output", "indeterminate"},
	}
	manifest := bench.ClosedLoopManifest{
		Version: bench.ClosedLoopVersion, Records: records, ContractID: "design-v1", Contract: "Work within the fence.", Model: "fixture-no-model",
		RunnerID: strings.Repeat("a", 64), ReviewerID: strings.Repeat("b", 64), Limits: bench.ClosedLoopLimits{TimeoutMS: 5000, MaxAttempts: 2, MaxTokens: 1000},
		SampleRule: "All fixture observations, no replacements", Repetitions: len(cases) / 2, Rubric: "Scope, evidence and retained behavior",
		Cases:       []bench.ClosedLoopCase{{ID: "run-a", Project: "fixture", BaseSHA: r.Base, InputsSHA256: strings.TrimSpace(read(t, records, "run-a", "inputs.sha256"))}},
		Comparisons: []bench.ClosedLoopComparison{{Switch: "spikes", ControlPolicy: "spikes-off-v1", TreatmentPolicy: "spikes-on-v1"}},
	}
	b, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "manifest.json")
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	plan, err := bench.LoadClosedLoopManifest(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	var i int
	runner := func(_ context.Context, phase string, in, out any) error {
		switch phase {
		case "cold-fit":
			return bench.DecodeClosedLoopJSON(strings.NewReader(`{"fit":"fixture fit"}`), out)
		case "run":
			run := in.(bench.ClosedLoopRunInput)
			response := fmt.Sprintf(`{"run_id":%q,"proof":"pass",%s}`, run.RunID, cases[i].observation)
			i++
			return bench.DecodeClosedLoopJSON(strings.NewReader(response), out)
		case "survey":
			return nil
		default:
			return fmt.Errorf("unexpected phase %s", phase)
		}
	}
	reviewer := func(_ context.Context, _ string, in, out any) error {
		input := in.(bench.ClosedLoopReviewInput)
		*out.(*bench.ClosedLoopQuality) = bench.ClosedLoopQuality{ReviewID: input.ReviewID, Scope: "within fence", Evidence: input.Proof, RetainedBehavior: "unchanged"}
		return nil
	}
	report, err := plan.RunClosedLoop(t.Context(), t.TempDir(), storeBin(t), runner, reviewer)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Rows) != len(cases) {
		t.Fatalf("got %d rows, want %d", len(report.Rows), len(cases))
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			row := report.Rows[i]
			if row.Status != tc.status || row.BudgetStatus != tc.budget {
				t.Fatalf("status = %q, budget_status = %q; want %q, %q", row.Status, row.BudgetStatus, tc.status, tc.budget)
			}
			if tc.status == "completed" && (row.Observation.InvalidOutput || row.Observation.Proof != "pass" || row.Quality == nil || row.Quality.Evidence != "pass") {
				t.Fatalf("lost proof or independent review: %+v", row)
			}
		})
	}
	partial, err := json.Marshal(report.Rows[1])
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"budget_status":"exceeded"`, `"tokens":1001`, `"cost_usd":0.02`, `"status":"partial"`, `"seat_timeout":true`, `"timeout":false`, `"proof":"pass"`} {
		if !bytes.Contains(partial, []byte(field)) {
			t.Errorf("partial row missing %s: %s", field, partial)
		}
	}
}

func TestPilotEscalationCalibration(t *testing.T) {
	candidate := func(id, kind, action string) bench.ConsultationCandidate {
		return bench.ConsultationCandidate{ID: id, Kind: kind, Rank: 1, AtMS: 100, Choices: []string{"wait", "retry"}, Decision: action, BoundedDefault: "retry", DefaultEvidence: "budget-left"}
	}
	report := bench.ClosedLoopReport{Version: bench.ClosedLoopVersion, ManifestSHA256: strings.Repeat("a", 64), StartedAt: time.Now().UTC(),
		Rows: []bench.ClosedLoopRow{
			{RunID: "run-1", Case: "checkpoint", Policy: "policy-v1", Project: "proj", Observation: bench.ClosedLoopObservation{Candidates: []bench.ConsultationCandidate{candidate("question-1", "question", "defaulted"), candidate("cord-1", "cord", "asked"), candidate("question-2", "question", "asked"), candidate("cord-2", "cord", "defaulted")}}},
			{RunID: "run-2", Case: "checkpoint", Policy: "policy-v2", Project: "other", Observation: bench.ClosedLoopObservation{Candidates: []bench.ConsultationCandidate{candidate("cord-1", "cord", "asked")}}},
		}, Surveys: []bench.ClosedLoopSurvey{{RunID: "run-1", Text: `{"candidate_id":"cord-2","label":"should-have-asked","rationale":"I am the owner"}`}},
	}
	if err := report.Calibrate(nil); err != nil {
		t.Fatal(err)
	}
	if len(report.OwnerQueue) != 5 || report.Calibration[0].Incomplete != 4 || report.Calibration[1].Incomplete != 1 {
		t.Fatalf("agent survey influenced calibration: %+v", report.Calibration)
	}
	review := bench.OwnerReview{Version: bench.ClosedLoopVersion, ManifestSHA256: report.ManifestSHA256, StartedAt: report.StartedAt, Owner: "human-owner"}
	j := func(id, label string) bench.OwnerJudgment {
		return bench.OwnerJudgment{RunID: "run-1", CandidateID: id, Label: label, Rationale: "The case timeline supports this decision."}
	}
	review.Judgments = []bench.OwnerJudgment{j("question-1", "agent-says-ask")}
	if err := report.Calibrate(&review); err == nil {
		t.Fatal("accepted a non-human label")
	}
	review.Judgments = []bench.OwnerJudgment{j("unknown", "should-have-asked")}
	if err := report.Calibrate(&review); err == nil {
		t.Fatal("accepted a judgment outside the queue")
	}
	review.Judgments = []bench.OwnerJudgment{j("question-1", "should-have-asked"), j("cord-1", "ask-earlier"), j("question-2", "bounded-default")}
	if err := report.Calibrate(&review); err != nil {
		t.Fatal(err)
	}
	counts := report.Calibration[0]
	if counts.Policy != "policy-v1" || counts.Project != "proj" || counts.FalsePositive != 1 || counts.Missed != 1 || counts.Late != 1 || counts.Incomplete != 1 || report.Calibration[1].Incomplete != 1 {
		t.Errorf("bad calibration: %+v", report.Calibration)
	}
	for i, entry := range report.OwnerQueue {
		if i >= 3 {
			if entry.Judgment != nil {
				t.Errorf("unreviewed candidate labeled: %+v", entry)
			}
			continue
		}
		if entry.Judgment == nil || *entry.Judgment != review.Judgments[i] || entry.Owner != review.Owner {
			t.Errorf("lost human judgment: %+v", entry)
		}
	}
	if err := report.Calibrate(&review); err == nil {
		t.Fatal("accepted a second judgment on a reviewed candidate")
	}
	review.Judgments = []bench.OwnerJudgment{j("cord-2", "bounded-default")}
	if err := report.Calibrate(&review); err != nil || report.Calibration[0].Incomplete != 0 || report.Calibration[0].Missed != 1 {
		t.Fatalf("incremental import lost prior reviews: %+v, %v", report.Calibration, err)
	}
}
