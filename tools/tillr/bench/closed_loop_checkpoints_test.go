package bench_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/bench"
)

func TestPilotCheckpointReplay(t *testing.T) {
	identity(t)
	r, records := frozen(t, "run-a", nil)
	ctx := t.Context()
	spec := "R-DFD1: preserve boundary assertions and selector coverage. Whole-suite CPU is separate.\n"
	amendment := fmt.Sprintf("%x", sha256.Sum256([]byte(spec)))
	manifest := bench.ClosedLoopManifest{
		Version: bench.ClosedLoopVersion, Records: records, ContractID: "pilot-v1", Contract: "Use the amended scope.", Model: "fixture-no-model",
		RunnerID: strings.Repeat("a", 64), ReviewerID: strings.Repeat("b", 64), Limits: bench.ClosedLoopLimits{TimeoutMS: 5000, MaxAttempts: 3, MaxTokens: 1000},
		SampleRule: "Two repetitions per arm, no replacements", Repetitions: 2, Rubric: "Scope, proof and retained behavior",
		Comparisons: []bench.ClosedLoopComparison{{Switch: "rung-ladder", ControlPolicy: "retry-v1", TreatmentPolicy: "ladder-v1"}},
		PilotWitnesses: &bench.PilotWitnesses{
			MissingAuthorization: bench.PilotWitness{Fixture: "TestPilotRunRecovery", Verdict: "retry-authorization required"},
			InvalidSchema:        bench.PilotWitness{Fixture: "TestEndingToolsValidationAndParking", Verdict: "malformed ending call refused"},
			ResumeFault:          bench.PilotWitness{Fixture: "TestFailedDesignerResumeHoldsInsteadOfReplacing", Verdict: "held, not replaced"},
			Case2OfferedLanding:  bench.PilotWitness{Fixture: "TestPilotOfferedFormatRepair", Verdict: "unproved pack-sync, typed gate refusal, no scope escape"},
		},
	}
	path := filepath.Join(t.TempDir(), "manifest.json")
	write := func(path string, b []byte) {
		t.Helper()
		if err := os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeJSON := func(path string, value any) {
		t.Helper()
		b, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		write(path, b)
	}
	git := func(dir string, args ...string) string {
		t.Helper()
		s, err := execGit(dir, args...)
		if err != nil {
			t.Fatalf("git %v: %s (%v)", args, s, err)
		}
		return strings.TrimSpace(s)
	}
	zero, one, two := 0, 1, 2
	var states []bench.CheckpointState
	for i, kind := range []string{"tricky", "forced-split", "spike"} {
		dir := filepath.Join(records, kind, "inputs")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		git(r.Root, "checkout", "--detach", r.Head)
		write(filepath.Join(r.Root, "checkpoint.txt"), []byte(kind+"\n"))
		git(r.Root, "add", "checkpoint.txt")
		git(r.Root, "commit", "-m", kind)
		candidate := git(r.Root, "rev-parse", "HEAD")
		git(r.Root, "branch", "-f", "base", r.Base)
		git(r.Root, "branch", "-f", "candidate", candidate)
		git(r.Root, "bundle", "create", filepath.Join(dir, "repo.bundle"), "base", "candidate")
		for name, value := range map[string]string{"base_sha": r.Base + "\n", "brief.md": spec, "fence.txt": "checkpoint.txt\n", "conflict.json": "{\"allowed\":\"ruling only\"}\n"} {
			write(filepath.Join(dir, name), []byte(value))
		}
		pins := bench.Case1Checkpoint{Kind: kind, CandidateSHA: candidate, AmendmentSHA256: amendment}
		binding := bench.CheckpointRetryBinding{ItemID: "item-request-7d9c204113", Generation: i + 1, RunID: "run-current", EvidenceSHA256: strings.Repeat("c", 64)}
		ledger := bench.CheckpointLedger{BuildTries: &two, TrickyTries: &zero, ForcedDesignTries: &zero}
		if i > 0 {
			ledger.TrickyTries = &one
		}
		if i == 0 {
			ledger.RetryFor = &binding
			current := binding
			ledger.Authorization = &current
		}
		state := bench.CheckpointState{Case1Checkpoint: pins, BaseSHA: r.Base, ItemID: binding.ItemID, Generation: binding.Generation, Ruling: "R-DFD1", Ledger: ledger}
		states = append(states, state)
		writeJSON(filepath.Join(dir, "checkpoint.json"), state)
		digest, err := bench.ClosedLoopInputsDigest(dir)
		if err != nil {
			t.Fatal(err)
		}
		manifest.Cases = append(manifest.Cases, bench.ClosedLoopCase{ID: kind, Project: "fixture", BaseSHA: r.Base, InputsSHA256: digest, Checkpoint: &pins})
	}
	writeJSON(path, manifest)
	plan, err := bench.LoadClosedLoopManifest(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	first := filepath.Join(records, "tricky", "inputs")
	never := func(context.Context, string, any, any) error {
		t.Fatal("adapter called on mismatched input")
		return nil
	}
	scratch := t.TempDir()
	for _, tc := range []struct {
		name, reason string
		change       func(*bench.CheckpointState)
	}{
		{"candidate", "candidate", func(s *bench.CheckpointState) { s.CandidateSHA = r.Base }},
		{"amendment", "amendment digest mismatch", func(s *bench.CheckpointState) { s.AmendmentSHA256 = strings.Repeat("d", 64) }},
		{"stale authorization", "stale checkpoint retry authorization", func(s *bench.CheckpointState) {
			a := *s.Ledger.Authorization
			a.RunID = "run-stale"
			s.Ledger.Authorization = &a
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := states[0]
			tc.change(&state)
			writeJSON(filepath.Join(first, "checkpoint.json"), state)
			defer writeJSON(filepath.Join(first, "checkpoint.json"), states[0])
			if _, err := plan.RunClosedLoop(ctx, scratch, "", never, never); err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("got %v, want %q", err, tc.reason)
			}
		})
	}

	t.Run("candidate bundle ref", func(t *testing.T) {
		state := states[0]
		state.CandidateSHA = states[1].CandidateSHA
		writeJSON(filepath.Join(first, "checkpoint.json"), state)
		defer writeJSON(filepath.Join(first, "checkpoint.json"), states[0])
		// Even matching metadata and manifest digests cannot relabel the bundle.
		changed := manifest
		changed.Cases = append([]bench.ClosedLoopCase(nil), manifest.Cases...)
		changed.Cases[0].Checkpoint = &state.Case1Checkpoint
		digest, err := bench.ClosedLoopInputsDigest(first)
		if err != nil {
			t.Fatal(err)
		}
		changed.Cases[0].InputsSHA256 = digest
		changedPath := filepath.Join(t.TempDir(), "manifest.json")
		writeJSON(changedPath, changed)
		if _, err := bench.LoadClosedLoopManifest(ctx, changedPath); err == nil || !strings.Contains(err.Error(), "bundle refs do not match") {
			t.Fatalf("relabeled bundle accepted: %v", err)
		}
		if _, err := bench.StageReplayRoot(ctx, first, scratch, "candidate-ref", "unused-store"); err == nil || !strings.Contains(err.Error(), "bundle candidate does not match") {
			t.Fatalf("stager accepted relabeled bundle: %v", err)
		}
	})
	t.Run("missing authorization", func(t *testing.T) {
		state := states[0]
		state.Ledger.Authorization = nil
		writeJSON(filepath.Join(first, "checkpoint.json"), state)
		defer writeJSON(filepath.Join(first, "checkpoint.json"), states[0])
		if _, err := plan.RunClosedLoop(ctx, scratch, "", never, never); err == nil || !strings.Contains(err.Error(), "missing checkpoint retry authorization") {
			t.Fatalf("retry without authorization accepted: %v", err)
		}
	})

	var stores, worktrees []os.FileInfo
	sessions := map[string]bool{}
	distinct := func(path string, seen *[]os.FileInfo) {
		t.Helper()
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, other := range *seen {
			if os.SameFile(info, other) {
				t.Fatalf("shared resource %s", path)
			}
		}
		*seen = append(*seen, info)
	}
	runner := func(ctx context.Context, phase string, in, out any) error {
		switch phase {
		case "cold-fit":
			if in.(bench.ColdFitInput).Task.Brief != spec {
				t.Fatal("missing amended scope")
			}
			return bench.DecodeClosedLoopJSON(strings.NewReader(`{"fit":"fixture fit"}`), out)
		case "survey":
			return errors.New("no fixture survey")
		case "run":
			run := in.(bench.ClosedLoopRunInput)
			root := run.Root
			state := root.Checkpoint
			if state == nil || state.BaseSHA != r.Base || root.BaseSHA != r.Base || git(root.Worktree, "rev-parse", "HEAD") != state.CandidateSHA || run.Task.Brief != spec || !strings.Contains(run.Task.Context, "ruling only") {
				t.Fatalf("not reset to checkpoint: %+v", run)
			}
			if sessions[root.SessionID] || root.SessionID == "" {
				t.Fatal("session not reset")
			}
			sessions[root.SessionID] = true
			distinct(filepath.Join(root.Dir, ".tillr", "state.db"), &stores)
			distinct(root.Worktree, &worktrees)
			if state.Kind == "spike" && !run.Enabled {
				return context.DeadlineExceeded
			}
			attempts, changed, tokens, spend := 1, int64(17), int64(250), 0.02
			proof := "pass"
			if state.Kind == "tricky" && !run.Enabled {
				proof = "fail"
			}
			observation := bench.ClosedLoopObservation{RunID: run.RunID, Attempts: &attempts, ChangedPlanMS: &changed, Proof: proof, Converged: proof == "pass", FirstPass: proof == "pass"}
			if state.Kind != "tricky" || run.Enabled {
				observation.Usage = bench.Spend{Tokens: &tokens, CostUSD: &spend}
			}
			if state.Kind != "tricky" {
				// Execute bounded child work in this arm's actual candidate tree, not the old run.
				cmd := exec.CommandContext(ctx, "sh", "-ec", `test "$(cat checkpoint.txt)" = "$1"; printf '%s\n' child-verified >> checkpoint.txt`, "child", state.Kind)
				cmd.Dir = root.Worktree
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("child: %s (%v)", out, err)
				}
				observation.Children = []bench.CheckpointChild{{ID: "child-proof", Kind: "split", Proof: "pass", Evidence: "candidate checkpoint marker validated"}}
			}
			*out.(*bench.ClosedLoopObservation) = observation
			return nil
		}
		return fmt.Errorf("unexpected phase %s", phase)
	}
	reviewer := func(_ context.Context, _ string, in, out any) error {
		input := in.(bench.ClosedLoopReviewInput)
		if !strings.Contains(input.Patch, "checkpoint.txt") {
			t.Fatal("review did not see replay candidate")
		}
		*out.(*bench.ClosedLoopQuality) = bench.ClosedLoopQuality{ReviewID: input.ReviewID, Scope: "within fence", Evidence: input.Proof, RetainedBehavior: "unchanged"}
		return nil
	}
	report, err := plan.RunClosedLoop(ctx, scratch, storeBin(t), runner, reviewer)
	if err != nil {
		t.Fatal(err)
	}
	packet, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	var extracted bench.ClosedLoopReport
	if err := bench.DecodeClosedLoopJSON(strings.NewReader(string(packet)), &extracted); err != nil {
		t.Fatal(err)
	}
	if len(extracted.Rows) != 12 || len(extracted.CheckpointInputs) != 3 || !reflect.DeepEqual(extracted.PilotWitnesses, manifest.PilotWitnesses) {
		t.Fatalf("not a complete packet: %s", packet)
	}
	for i, row := range extracted.Rows {
		if row.Case != manifest.Cases[i/4].ID || row.Enabled != (i%2 == 1) || row.Repetition != (i%4)/2+1 || row.ElapsedMS < 0 {
			t.Fatalf("row %d: %+v", i, row)
		}
		got := row.Observation
		if row.Case == "spike" && !row.Enabled {
			if row.Status != "timeout" || !got.Timeout || got.Usage.CostUSD != nil || got.Attempts != nil || row.Quality != nil {
				t.Fatalf("timeout row: %+v", row)
			}
			continue
		}
		want := "pass"
		if row.Case == "tricky" && !row.Enabled {
			want = "fail"
		}
		if row.Quality == nil || row.Quality.Scope != "within fence" || row.Quality.Evidence != want || got.Proof != want || got.ChangedPlanMS == nil || *got.ChangedPlanMS != 17 || got.Attempts == nil || *got.Attempts != 1 {
			t.Fatalf("scope/proof/time/attempt: %+v", row)
		}
		if want == "fail" {
			if got.Usage.CostUSD != nil || got.Usage.Tokens != nil || got.Converged {
				t.Fatalf("failure/unknown: %+v", got)
			}
		} else if got.Usage.CostUSD == nil || *got.Usage.CostUSD != 0.02 || got.Usage.Tokens == nil || *got.Usage.Tokens != 250 {
			t.Fatalf("spend: %+v", got)
		}
		if row.Case != "tricky" && (len(got.Children) != 1 || got.Children[0].Proof != "pass") {
			t.Fatalf("child proof: %+v", got)
		}
	}
	t.Run("focused spike checkpoint", func(t *testing.T) {
		focused := manifest
		focused.Mode = "replay"
		focused.Cases = manifest.Cases[2:]
		focused.PilotWitnesses = nil
		path := filepath.Join(t.TempDir(), "manifest.json")
		writeJSON(path, focused)
		plan, err := bench.LoadClosedLoopManifest(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		inputs := plan.CheckpointInputs()
		if len(inputs) != 1 || inputs[0].Case != "spike" || inputs[0].Status != "verified" {
			t.Fatalf("unexpected checkpoint inputs: %+v", inputs)
		}
		stores, worktrees = nil, nil
		clear(sessions)
		report, err := plan.RunClosedLoop(ctx, t.TempDir(), storeBin(t), runner, reviewer)
		if err != nil {
			t.Fatal(err)
		}
		if report.PilotWitnesses != nil || len(report.Rows) != 2*focused.Repetitions {
			t.Fatalf("unexpected focused report: %+v", report)
		}
		for _, row := range report.Rows {
			if row.Case != "spike" || row.Enabled && (!row.Observation.Converged || row.Quality == nil || row.Quality.Evidence != "pass") {
				t.Fatalf("unexpected focused row: %+v", row)
			}
		}
	})

	// Leave behind an old outcome, remove only the candidate checkpoint input, and
	// verify that the other two cases still run but the lost checkpoint never does.
	lost := filepath.Join(records, "spike")
	if err := os.MkdirAll(filepath.Join(lost, "sealed"), 0700); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(lost, "sealed", "gate.verdict.json"), []byte(`{"outcome":"pass"}`))
	if err := os.Remove(filepath.Join(lost, "inputs", "checkpoint.json")); err != nil {
		t.Fatal(err)
	}
	stores, worktrees = nil, nil
	missing, err := plan.RunClosedLoop(ctx, scratch, storeBin(t), runner, reviewer)
	if err != nil || len(missing.Rows) != 8 || len(missing.CheckpointInputs) != 3 || missing.CheckpointInputs[2].Status != "missing-input" || missing.CheckpointInputs[2].Detail != "missing checkpoint.json" {
		t.Fatalf("missing checkpoint: %+v (%v)", missing, err)
	}
	for _, r := range missing.Rows {
		if r.Case == "spike" {
			t.Fatalf("dispatched lost checkpoint: %+v", r)
		}
	}
}
