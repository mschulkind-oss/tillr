package bench

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr/procgroup"
)

const ClosedLoopVersion = 1

// ClosedLoopManifest shares all inputs across a pair. Only the named switch and
// its effective policy identity differ; a switch never changes production config.
type ClosedLoopManifest struct {
	Version        int                    `json:"version"`
	Mode           string                 `json:"mode,omitempty"` // replay opts out of the full pilot matrix requirement
	Records        string                 `json:"records"`
	ContractID     string                 `json:"contract_id"`
	Contract       string                 `json:"contract"`
	Model          string                 `json:"model"`
	RunnerID       string                 `json:"runner_id"`
	ReviewerID     string                 `json:"reviewer_id"`
	Limits         ClosedLoopLimits       `json:"limits"`
	SampleRule     string                 `json:"sample_rule"`
	Repetitions    int                    `json:"repetitions"`
	Rubric         string                 `json:"rubric"`
	Cases          []ClosedLoopCase       `json:"cases"`
	Comparisons    []ClosedLoopComparison `json:"comparisons"`
	PilotWitnesses *PilotWitnesses        `json:"pilot_witnesses,omitempty"`
}

type ClosedLoopLimits struct {
	TimeoutMS   int64 `json:"timeout_ms"`
	MaxAttempts int   `json:"max_attempts"`
	MaxTokens   int64 `json:"max_tokens"`
}

type ClosedLoopCase struct {
	ID           string               `json:"id"`
	Project      string               `json:"project"`
	BaseSHA      string               `json:"base_sha"`
	InputsSHA256 string               `json:"inputs_sha256"`
	PublicCodes  []string             `json:"public_codes,omitempty"`
	Checkpoint   *Case1Checkpoint     `json:"checkpoint,omitempty"`
	Admission    *ClosedLoopAdmission `json:"admission,omitempty"`
}

type ClosedLoopComparison struct {
	Switch          string `json:"switch"` // spikes, designer-tool-limits, or rung-ladder
	ControlPolicy   string `json:"control_policy"`
	TreatmentPolicy string `json:"treatment_policy"`
}

type ClosedLoopTask struct {
	Brief      string `json:"brief"`
	Fence      string `json:"fence"`
	Context    string `json:"context,omitempty"` // frozen conflict/amendment context, if present
	checkpoint *CheckpointState
}

type sealedCase struct {
	ClosedLoopCase
	task      ClosedLoopTask
	inputsDir string
}

type ClosedLoopPlan struct {
	manifest         ClosedLoopManifest
	identity         string
	manifestDir      string
	checkpointInputs []CheckpointInputResult
}

func (p *ClosedLoopPlan) Identity() string { return p.identity }

var closedLoopID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,95}$`)
var closedLoopSHA = regexp.MustCompile(`^[a-f0-9]{64}$`)
var closedLoopCommit = regexp.MustCompile(`^[a-f0-9]{40}([a-f0-9]{24})?$`)

// DecodeClosedLoopJSON refuses extra fields and trailing values, including when
// reading runner output or the separate operator-supplied owner review file.
func DecodeClosedLoopJSON(r io.Reader, dst any) error {
	d := json.NewDecoder(r)
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil {
		return err
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return errors.New("unexpected trailing JSON")
	}
	return nil
}

func LoadClosedLoopManifest(ctx context.Context, path string) (*ClosedLoopPlan, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var m ClosedLoopManifest
	if err := DecodeClosedLoopJSON(bytes.NewReader(raw), &m); err != nil {
		return nil, err
	}
	if err := m.validate(); err != nil {
		return nil, err
	}
	p := &ClosedLoopPlan{manifest: m, manifestDir: filepath.Dir(path), identity: fmt.Sprintf("%x", sha256.Sum256(raw))}
	_, results, err := p.inputs(ctx, "")
	if err != nil {
		return nil, err
	}
	p.checkpointInputs = results
	return p, nil
}

func (m ClosedLoopManifest) validate() error {
	if m.Version != ClosedLoopVersion {
		return fmt.Errorf("unsupported closed-loop manifest version %d", m.Version)
	}
	if m.Mode != "" && m.Mode != "replay" {
		return fmt.Errorf("unknown closed-loop manifest mode %q", m.Mode)
	}
	for _, field := range []string{m.Records, m.ContractID, m.Contract, m.Model, m.RunnerID, m.ReviewerID, m.SampleRule, m.Rubric} {
		if strings.TrimSpace(field) == "" {
			return errors.New("records, contract, model, runner, reviewer, sample rule and rubric must be frozen")
		}
	}
	if !closedLoopSHA.MatchString(m.RunnerID) || !closedLoopSHA.MatchString(m.ReviewerID) || m.RunnerID == m.ReviewerID {
		return errors.New("runner and independent reviewer must have distinct SHA-256 identities")
	}
	if m.Limits.TimeoutMS <= 0 || m.Limits.TimeoutMS > int64((1<<63-1)/time.Millisecond) || m.Limits.MaxAttempts <= 0 || m.Limits.MaxTokens <= 0 || m.Repetitions <= 0 || len(m.Cases) == 0 || len(m.Comparisons) == 0 {
		return errors.New("positive limits and repetitions, cases and comparisons are required")
	}
	seen := map[string]bool{}
	for _, c := range m.Cases {
		if seen[c.ID] || !closedLoopID.MatchString(c.ID) || !closedLoopID.MatchString(c.Project) || c.Checkpoint == nil && (!closedLoopCommit.MatchString(c.BaseSHA) || !closedLoopSHA.MatchString(c.InputsSHA256)) {
			return fmt.Errorf("invalid or duplicate frozen case %q", c.ID)
		}
		seen[c.ID] = true
		if c.Admission != nil && (!validProofCommand(c.Admission.ProofCmd) || c.Admission.ReferencePatch == "") {
			return fmt.Errorf("case %s: fixture admission needs proof_cmd and reference_patch", c.ID)
		}
		codes := map[string]bool{}
		for _, code := range c.PublicCodes {
			if codes[code] || !closedLoopID.MatchString(code) {
				return fmt.Errorf("case %s: invalid or duplicate public consultation code", c.ID)
			}
			codes[code] = true
		}
	}
	clear(seen)
	for _, c := range m.Comparisons {
		switch c.Switch {
		case "spikes", "designer-tool-limits", "rung-ladder":
		default:
			return fmt.Errorf("unknown comparison %q", c.Switch)
		}
		if seen[c.Switch] || !closedLoopID.MatchString(c.ControlPolicy) || !closedLoopID.MatchString(c.TreatmentPolicy) || c.ControlPolicy == c.TreatmentPolicy {
			return fmt.Errorf("comparison %q needs unique switch and distinct effective policy identities", c.Switch)
		}
		seen[c.Switch] = true
	}
	return m.validateCheckpoints()
}

// ClosedLoopInputsDigest pins exactly the replay inputs used in both arms.
// The old run request and sealed results are not new experiment inputs.
func ClosedLoopInputsDigest(inputsDir string) (string, error) {
	digest, _, _, err := readClosedLoopInputs(inputsDir, "")
	return digest, err
}

// ClosedLoopAdmissionInputsDigest also pins the selected admission patch bytes.
func ClosedLoopAdmissionInputsDigest(inputsDir string, admission ClosedLoopAdmission) (string, error) {
	digest, _, _, err := readClosedLoopInputs(inputsDir, "", admission.patchPaths()...)
	return digest, err
}

func readClosedLoopInputs(dir, snapshot string, admissionPatches ...string) (string, string, ClosedLoopTask, error) {
	h := sha256.New()
	var base string
	var task ClosedLoopTask
	for _, name := range []string{"base_sha", "brief.md", "fence.txt", "conflict.json", checkpointFile, "repo.bundle"} {
		path := filepath.Join(dir, name)
		info, err := os.Lstat(path)
		if (name == "conflict.json" || name == checkpointFile) && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", "", task, err
		}
		if !info.Mode().IsRegular() {
			return "", "", task, fmt.Errorf("%s must be a regular file", path)
		}
		if name == "repo.bundle" {
			// The bundle is last, so its bytes need no trailing framing.
			fmt.Fprintf(h, "%s\x00", name)
			if err := hashReplayBundle(h, path, snapshot); err != nil {
				return "", "", task, err
			}
			continue
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return "", "", task, err
		}
		fmt.Fprintf(h, "%s\x00%d\x00", name, len(b))
		h.Write(b)
		switch name {
		case "base_sha":
			base = strings.TrimSpace(string(b))
		case "brief.md":
			task.Brief = string(b)
		case "fence.txt":
			task.Fence = string(b)
		case "conflict.json":
			task.Context = string(b)
		case checkpointFile:
			task.checkpoint, err = decodeCheckpoint(b, []byte(task.Brief), base)
			if err != nil {
				return "", "", task, err
			}
		}
		if snapshot != "" {
			if err := os.WriteFile(filepath.Join(snapshot, name), b, 0600); err != nil {
				return "", "", task, err
			}
		}
	}
	for _, name := range admissionPatches {
		patch, err := admissionPatch(dir, name)
		if err != nil {
			return "", "", task, err
		}
		if snapshot != "" {
			path := filepath.Join(snapshot, name)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				return "", "", task, err
			}
			f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if err != nil {
				return "", "", task, err
			}
			_, err = f.Write(patch)
			if err := errors.Join(err, f.Close()); err != nil {
				return "", "", task, err
			}
		}
		// Start a new framed digest; the bundle ends the legacy digest stream.
		prior := h.Sum(nil)
		h.Reset()
		fmt.Fprintf(h, "admission\x00%x\x00%s\x00%d\x00", prior, name, len(patch))
		h.Write(patch)
	}
	return hex.EncodeToString(h.Sum(nil)), base, task, nil
}

func hashReplayBundle(hash io.Writer, src, snapshot string) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	if snapshot == "" {
		_, err = io.Copy(hash, f)
		return err
	}
	out, err := os.OpenFile(filepath.Join(snapshot, "repo.bundle"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = io.Copy(io.MultiWriter(out, hash), f)
	return errors.Join(err, out.Close())
}

// CheckpointInputs reports which Case 1 inputs were present at manifest load.
func (p *ClosedLoopPlan) CheckpointInputs() []CheckpointInputResult {
	return slices.Clone(p.checkpointInputs)
}

func (p *ClosedLoopPlan) inputs(ctx context.Context, snapshot string) ([]sealedCase, []CheckpointInputResult, error) {
	records := p.manifest.Records
	if !filepath.IsAbs(records) {
		records = filepath.Join(p.manifestDir, records)
	}
	records, err := filepath.Abs(records)
	if err != nil {
		return nil, nil, err
	}
	var cases []sealedCase
	var results []CheckpointInputResult
	for _, c := range p.manifest.Cases {
		missingInput := func(detail string) {
			results = append(results, CheckpointInputResult{c.ID, *c.Checkpoint, "missing-input", detail})
		}
		if c.unpinnedCheckpoint() {
			missingInput("no frozen checkpoint pins")
			continue
		}
		src := filepath.Join(records, c.ID, "inputs")
		if c.Checkpoint != nil {
			missingFile := ""
			for _, name := range []string{"base_sha", "brief.md", "fence.txt", "conflict.json", checkpointFile, "repo.bundle"} {
				if _, err := os.Lstat(filepath.Join(src, name)); errors.Is(err, os.ErrNotExist) {
					missingFile = name
					break
				} else if err != nil {
					return nil, nil, err
				}
			}
			if missingFile != "" {
				missingInput("missing " + missingFile)
				continue
			}
		}
		var dst string
		if snapshot != "" {
			dst = filepath.Join(snapshot, c.ID)
			if err := os.Mkdir(dst, 0700); err != nil {
				return nil, nil, err
			}
		}
		var patches []string
		if c.Admission != nil {
			patches = c.Admission.patchPaths()
		}
		digest, base, task, err := readClosedLoopInputs(src, dst, patches...)
		if err != nil {
			return nil, nil, fmt.Errorf("case %s: %w", c.ID, err)
		}
		if dst == "" {
			dst = src
		}
		state := task.checkpoint
		task.checkpoint = nil
		if c.Checkpoint != nil {
			if state == nil || state.Case1Checkpoint != *c.Checkpoint {
				return nil, nil, fmt.Errorf("case %s: checkpoint candidate, amendment or kind does not match frozen manifest", c.ID)
			}
			results = append(results, CheckpointInputResult{c.ID, *c.Checkpoint, "verified", ""})
		} else if state != nil {
			return nil, nil, fmt.Errorf("case %s: checkpoint state requires checkpoint pins", c.ID)
		}
		if digest != c.InputsSHA256 || base != c.BaseSHA || strings.TrimSpace(task.Brief) == "" {
			return nil, nil, fmt.Errorf("case %s: input digest, base or brief does not match frozen manifest", c.ID)
		}
		heads, err := git(ctx, dst, nil, nil, "bundle", "list-heads", filepath.Join(dst, "repo.bundle"))
		want := []string{base + " refs/heads/base"}
		if state != nil {
			want = append(want, state.CandidateSHA+" refs/heads/candidate")
		}
		got := strings.Split(strings.TrimSpace(string(heads)), "\n")
		slices.Sort(got)
		slices.Sort(want)
		if err != nil || !slices.Equal(got, want) {
			return nil, nil, fmt.Errorf("case %s: bundle refs do not match frozen base and candidate pins", c.ID)
		}
		cases = append(cases, sealedCase{c, task, dst})
	}
	return cases, results, nil
}

// ColdFitInput intentionally has no policy, arm, rubric, outcome or historical result.
type ColdFitInput struct {
	ContractID string         `json:"contract_id"`
	Contract   string         `json:"contract"`
	Task       ClosedLoopTask `json:"task"`
}

type ClosedLoopRunInput struct {
	RunID       string           `json:"run_id"`
	Root        ReplayRoot       `json:"root"`
	Task        ClosedLoopTask   `json:"task"`
	ContractID  string           `json:"contract_id"`
	Contract    string           `json:"contract"`
	Model       string           `json:"model"`
	Limits      ClosedLoopLimits `json:"limits"`
	Policy      string           `json:"policy"`
	Switch      string           `json:"switch"`
	Enabled     bool             `json:"enabled"`
	PublicCodes []string         `json:"public_codes,omitempty"`
	ProofCmd    []string         `json:"proof_cmd,omitempty"`
	GoTestJSON  bool             `json:"go_test_json,omitempty"`
}

// ClosedLoopObservation is the runner's structured measurement, not a survey.
// Nil timing and usage values mean unobserved or unknown, never zero.
type ClosedLoopObservation struct {
	RunID         string                  `json:"run_id"`
	Attempts      *int                    `json:"attempts"`
	ChangedPlanMS *int64                  `json:"changed_plan_ms"`
	Converged     bool                    `json:"converged"`
	FirstPass     bool                    `json:"first_pass"`
	Usage         Spend                   `json:"usage"`
	Proof         string                  `json:"proof"` // pass, fail, or missing
	InvalidOutput bool                    `json:"invalid_output"`
	Timeout       bool                    `json:"timeout"`
	SeatTimeout   bool                    `json:"seat_timeout,omitempty"`
	Candidates    []ConsultationCandidate `json:"candidates"`
	Children      []CheckpointChild       `json:"children,omitempty"`
}

type ClosedLoopReviewInput struct {
	ReviewID string         `json:"review_id"`
	Task     ClosedLoopTask `json:"task"`
	Rubric   string         `json:"rubric"`
	Patch    string         `json:"patch"`
	Proof    string         `json:"proof"`
}

type ClosedLoopQuality struct {
	ReviewID         string `json:"review_id"`
	Scope            string `json:"scope"`
	Evidence         string `json:"evidence"`
	RetainedBehavior string `json:"retained_behavior"`
}

// ClosedLoopCall handles one phase of the offline JSON protocol. A call must
// honor cancellation. The reviewer receives no arm labels or replay paths.
type ClosedLoopCall func(context.Context, string, any, any) error

type ClosedLoopRow struct {
	RunID        string                `json:"run_id"`
	Case         string                `json:"case"`
	Project      string                `json:"project"`
	BaseSHA      string                `json:"base_sha"`
	Switch       string                `json:"switch"`
	Enabled      bool                  `json:"enabled"`
	Policy       string                `json:"policy"`
	Repetition   int                   `json:"repetition"`
	ElapsedMS    int64                 `json:"elapsed_ms"`
	Status       string                `json:"status"`
	BudgetStatus string                `json:"budget_status"`
	Observation  ClosedLoopObservation `json:"observation"`
	Quality      *ClosedLoopQuality    `json:"quality"`
}

type ClosedLoopPrediction struct {
	Case string `json:"case"`
	Fit  string `json:"fit"`
}

type ClosedLoopSurveyInput struct {
	Run     ClosedLoopRunInput    `json:"run"`
	Outcome ClosedLoopObservation `json:"outcome"`
}

type ClosedLoopSurvey struct {
	RunID string `json:"run_id"`
	Text  string `json:"text"`
}

type ClosedLoopArmSummary struct {
	Switch        string  `json:"switch"`
	Enabled       bool    `json:"enabled"`
	Runs          int     `json:"runs"`
	FirstPasses   int     `json:"first_passes"`
	FirstPassRate float64 `json:"first_pass_rate"`
}

type ClosedLoopReport struct {
	Version          int                     `json:"version"`
	ManifestSHA256   string                  `json:"manifest_sha256"`
	StartedAt        time.Time               `json:"started_at"`
	Predictions      []ClosedLoopPrediction  `json:"predictions"`
	Rows             []ClosedLoopRow         `json:"rows"`
	Arms             []ClosedLoopArmSummary  `json:"arms"`
	Surveys          []ClosedLoopSurvey      `json:"surveys"`
	OwnerQueue       []Consultation          `json:"owner_queue"`
	Calibration      []CalibrationCount      `json:"calibration"`
	CheckpointInputs []CheckpointInputResult `json:"checkpoint_inputs,omitempty"`
	PilotWitnesses   *PilotWitnesses         `json:"pilot_witnesses,omitempty"`
}

// RunClosedLoop takes a private snapshot before the first prediction and runs
// each repetition in a new non-landing replay root. Runner failures are data;
// even an invalid response or a timeout cannot remove a scheduled row.
func (p *ClosedLoopPlan) RunClosedLoop(ctx context.Context, scratch, storeBin string, runner, reviewer ClosedLoopCall) (ClosedLoopReport, error) {
	var report ClosedLoopReport
	if runner == nil || reviewer == nil {
		return report, errors.New("runner and independent reviewer are required")
	}
	if scratch != "" {
		var err error
		scratch, err = filepath.Abs(scratch)
		if err != nil {
			return report, err
		}
	}
	tmp, err := os.MkdirTemp(scratch, "closed-loop-")
	if err != nil {
		return report, err
	}
	defer os.RemoveAll(tmp)
	cases, inputs, err := p.inputs(ctx, tmp)
	if err != nil {
		return report, err
	}
	if err := p.verifyAdmission(ctx, cases); err != nil {
		return report, err
	}
	m := p.manifest
	timeout := time.Duration(m.Limits.TimeoutMS) * time.Millisecond
	report = ClosedLoopReport{Version: ClosedLoopVersion, ManifestSHA256: p.identity, StartedAt: time.Now().UTC(), CheckpointInputs: inputs, PilotWitnesses: m.PilotWitnesses}
	for _, c := range cases {
		var prediction ClosedLoopFit
		err := callClosedLoop(ctx, timeout, runner, "cold-fit", ColdFitInput{m.ContractID, m.Contract, c.task}, &prediction)
		if err != nil || strings.TrimSpace(prediction.Fit) == "" {
			return report, fmt.Errorf("case %s: missing cold fit prediction; no arms started", c.ID)
		}
		report.Predictions = append(report.Predictions, ClosedLoopPrediction{c.ID, prediction.Fit})
	}
	type followUp struct {
		row    int
		run    ClosedLoopRunInput
		review *ClosedLoopReviewInput
	}
	var followUps []followUp
	for _, cmp := range m.Comparisons {
		for _, c := range cases {
			for rep := 1; rep <= m.Repetitions; rep++ {
				for _, enabled := range []bool{false, true} {
					policy := cmp.ControlPolicy
					if enabled {
						policy = cmp.TreatmentPolicy
					}
					id := fmt.Sprintf("run-%d", len(report.Rows)+1)
					row := ClosedLoopRow{RunID: id, Case: c.ID, Project: c.Project, BaseSHA: c.BaseSHA, Switch: cmp.Switch, Enabled: enabled, Policy: policy, Repetition: rep,
						Status: "staging-failed", BudgetStatus: "indeterminate", Observation: ClosedLoopObservation{RunID: id, Proof: "missing"}}
					start := time.Now()
					stageCtx, cancel := context.WithTimeout(ctx, timeout)
					root, err := StageReplayRoot(stageCtx, c.inputsDir, filepath.Join(tmp, "roots"), id, storeBin)
					cancel()
					if err != nil {
						row.ElapsedMS = time.Since(start).Milliseconds()
						if errors.Is(stageCtx.Err(), context.DeadlineExceeded) {
							row.Observation.Timeout = true
						}
						report.Rows = append(report.Rows, row)
						continue
					}
					input := ClosedLoopRunInput{id, *root, c.task, m.ContractID, m.Contract, m.Model, m.Limits, policy, cmp.Switch, enabled, slices.Clone(c.PublicCodes), nil, false}
					if c.Admission != nil {
						input.ProofCmd = slices.Clone(c.Admission.ProofCmd)
						input.GoTestJSON = c.Admission.GoTestJSON
					}
					start = time.Now()
					var observation ClosedLoopObservation
					err = callClosedLoop(ctx, timeout, runner, "run", input, &observation)
					row.ElapsedMS = time.Since(start).Milliseconds()
					switch {
					case errors.Is(err, context.DeadlineExceeded):
						row.Status = "timeout"
						row.Observation.Timeout = true
					case errors.Is(err, errClosedLoopJSON), err == nil && (!observation.validFor(row, m.Limits, c.PublicCodes) || !validCheckpointChildren(c.Checkpoint, observation)):
						row.Status = "invalid-output"
						row.Observation.InvalidOutput = true
					case err != nil:
						row.Status = "runner-failed"
					default:
						row.Observation = observation
						row.BudgetStatus = observation.tokenBudgetStatus(m.Limits.MaxTokens)
						row.Status = "completed"
						if observation.InvalidOutput {
							row.Status = "invalid-output"
						}
						if observation.Timeout {
							row.Status = "timeout"
						}
					}
					next := followUp{row: len(report.Rows), run: input}
					if row.Status == "completed" {
						if patch, err := reviewPatch(ctx, timeout, *root); err == nil {
							if blindID, err := newSessionID(); err == nil {
								next.review = &ClosedLoopReviewInput{blindID, c.task, m.Rubric, patch, row.Observation.Proof}
							}
						}
					}
					report.Rows = append(report.Rows, row)
					followUps = append(followUps, next)
				}
			}
		}
	}
	// Review in opaque-ID order, not the alternating arm execution order.
	slices.SortFunc(followUps, func(a, b followUp) int {
		if a.review == nil && b.review == nil {
			return 0
		}
		if a.review == nil {
			return -1
		}
		if b.review == nil {
			return 1
		}
		return strings.Compare(a.review.ReviewID, b.review.ReviewID)
	})
	for _, f := range followUps {
		if f.review != nil {
			var quality ClosedLoopQuality
			if err := callClosedLoop(ctx, timeout, reviewer, "quality", *f.review, &quality); err == nil && quality.ReviewID == f.review.ReviewID && quality.Scope != "" && quality.Evidence != "" && quality.RetainedBehavior != "" {
				report.Rows[f.row].Quality = &quality
			}
		}
	}
	for _, f := range followUps {
		var survey ClosedLoopSurvey
		input := ClosedLoopSurveyInput{f.run, report.Rows[f.row].Observation}
		if err := callClosedLoop(ctx, timeout, runner, "survey", input, &survey); err == nil && survey.RunID == f.run.RunID && survey.Text != "" {
			report.Surveys = append(report.Surveys, survey)
		}
	}
	for _, cmp := range m.Comparisons {
		for _, enabled := range []bool{false, true} {
			a := ClosedLoopArmSummary{Switch: cmp.Switch, Enabled: enabled}
			for _, r := range report.Rows {
				if r.Switch == a.Switch && r.Enabled == a.Enabled {
					a.Runs++
					if r.Observation.FirstPass {
						a.FirstPasses++
					}
				}
			}
			if a.Runs != 0 {
				a.FirstPassRate = float64(a.FirstPasses) / float64(a.Runs)
				report.Arms = append(report.Arms, a)
			}
		}
	}
	if err := report.Calibrate(nil); err != nil {
		return report, err
	}
	return report, nil
}

func (o ClosedLoopObservation) validFor(r ClosedLoopRow, limits ClosedLoopLimits, publicCodes []string) bool {
	if o.RunID != r.RunID || o.Proof != "pass" && o.Proof != "fail" && o.Proof != "missing" {
		return false
	}
	switch o.Usage.Status {
	case "", "measured", "unknown", "partial":
	default:
		return false
	}
	if o.Attempts != nil && (*o.Attempts < 0 || *o.Attempts > limits.MaxAttempts) || o.Usage.Tokens != nil && *o.Usage.Tokens < 0 || o.Usage.CostUSD != nil && (*o.Usage.CostUSD < 0 || math.IsNaN(*o.Usage.CostUSD) || math.IsInf(*o.Usage.CostUSD, 0)) {
		return false
	}
	if o.ChangedPlanMS != nil && (*o.ChangedPlanMS < 0 || *o.ChangedPlanMS > limits.TimeoutMS) {
		return false
	}
	if o.Converged && (o.Timeout || o.InvalidOutput || o.Attempts == nil || *o.Attempts == 0) || o.FirstPass && (!o.Converged || *o.Attempts != 1 || o.Proof != "pass") {
		return false
	}
	seen := map[string]bool{}
	for _, c := range o.Candidates {
		if seen[c.ID] || !c.valid() || c.AtMS > limits.TimeoutMS || !slices.Contains(publicCodes, c.ID) {
			return false
		}
		for _, choice := range c.Choices {
			if !slices.Contains(publicCodes, choice) {
				return false
			}
		}
		if c.DefaultEvidence != "" && !slices.Contains(publicCodes, c.DefaultEvidence) {
			return false
		}
		seen[c.ID] = true
	}
	return true
}

func (o ClosedLoopObservation) tokenBudgetStatus(maxTokens int64) string {
	switch {
	case o.Usage.Tokens == nil:
		return "indeterminate"
	case *o.Usage.Tokens > maxTokens:
		return "exceeded"
	case o.Usage.Status == "" || o.Usage.Status == "measured":
		return "within"
	default:
		// A floor can prove a breach, but cannot prove the total stayed within budget.
		return "indeterminate"
	}
}

func callClosedLoop(ctx context.Context, timeout time.Duration, call ClosedLoopCall, phase string, in, out any) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	err := call(ctx, phase, in, out)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func reviewPatch(ctx context.Context, timeout time.Duration, root ReplayRoot) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if _, err := git(ctx, root.Worktree, nil, nil, "add", "-A"); err != nil {
		return "", err
	}
	patch, err := git(ctx, root.Worktree, nil, nil, "diff", "--cached", "--no-ext-diff", "--no-textconv", root.BaseSHA, "--")
	return string(patch), err
}

// Commands verifies the executable identities frozen in the manifest.
func (p *ClosedLoopPlan) Commands(runnerPath, reviewerPath string) (ClosedLoopCall, ClosedLoopCall, error) {
	verify := func(path, want string) (ClosedLoopCall, error) {
		path, err := filepath.Abs(path)
		if err != nil {
			return nil, err
		}
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			return nil, errors.New("adapter must be an executable file")
		}
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			return nil, err
		}
		if hex.EncodeToString(h.Sum(nil)) != want {
			return nil, errors.New("adapter does not match its frozen SHA-256 identity")
		}
		return closedLoopCommand(path), nil
	}
	runner, err := verify(runnerPath, p.manifest.RunnerID)
	if err != nil {
		return nil, nil, fmt.Errorf("runner: %w", err)
	}
	reviewer, err := verify(reviewerPath, p.manifest.ReviewerID)
	if err != nil {
		return nil, nil, fmt.Errorf("reviewer: %w", err)
	}
	return runner, reviewer, nil
}

var errClosedLoopJSON = errors.New("invalid benchmark adapter response")

// closedLoopCommand calls a trusted offline adapter, without a shell, once per
// phase. No captured stderr or malformed stdout goes into the published report.
func closedLoopCommand(path string) ClosedLoopCall {
	return func(ctx context.Context, phase string, in, out any) error {
		request := struct {
			Version int    `json:"version"`
			Phase   string `json:"phase"`
			Input   any    `json:"input"`
		}{ClosedLoopVersion, phase, in}
		raw, err := json.Marshal(request)
		if err != nil {
			return err
		}
		cmd := exec.CommandContext(ctx, path)
		cmd.Stdin = bytes.NewReader(raw)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error {
			if err := procgroup.Signal(cmd.Process.Pid, syscall.SIGKILL); !errors.Is(err, syscall.ESRCH) {
				return err
			}
			return os.ErrProcessDone
		}
		cmd.WaitDelay = time.Second
		switch input := in.(type) {
		case ClosedLoopRunInput:
			cmd.Dir = input.Root.Worktree
		case ClosedLoopSurveyInput:
			cmd.Dir = input.Run.Root.Worktree
		default:
			dir, err := os.MkdirTemp("", "closed-loop-adapter-")
			if err != nil {
				return err
			}
			defer os.RemoveAll(dir)
			cmd.Dir = dir
		}
		for _, entry := range gitEnv() {
			if !strings.HasPrefix(entry, "TILLR_") || strings.HasPrefix(entry, "TILLR_BENCH_") {
				cmd.Env = append(cmd.Env, entry)
			}
		}
		cmd.Env = append(cmd.Env, "TILLR_NON_LANDING=1")
		response, err := cmd.Output()
		if err != nil {
			return err
		}
		if err := DecodeClosedLoopJSON(bytes.NewReader(response), out); err != nil {
			return errClosedLoopJSON
		}
		return nil
	}
}

// ConsultationCandidate is a safe projection, not a raw prompt or transcript.
// Choices and evidence are operator-defined public codes, never secret payloads.
type ConsultationCandidate struct {
	ID              string   `json:"id"`
	Kind            string   `json:"kind"` // question or cord
	Rank            int      `json:"rank"`
	AtMS            int64    `json:"at_ms"`
	Choices         []string `json:"choices"`
	Decision        string   `json:"decision"`                   // asked or defaulted, simulated only
	BoundedDefault  string   `json:"bounded_default,omitempty"`  // choice code
	DefaultEvidence string   `json:"default_evidence,omitempty"` // public timeline evidence code
}

func (c ConsultationCandidate) valid() bool {
	if !closedLoopID.MatchString(c.ID) || c.Kind != "question" && c.Kind != "cord" || c.Rank < 0 || c.AtMS < 0 || len(c.Choices) < 2 {
		return false
	}
	choices := map[string]bool{}
	for _, choice := range c.Choices {
		if choices[choice] || !closedLoopID.MatchString(choice) {
			return false
		}
		choices[choice] = true
	}
	switch c.Decision {
	case "defaulted":
		return choices[c.BoundedDefault] && closedLoopID.MatchString(c.DefaultEvidence)
	case "asked":
		return c.BoundedDefault == "" && c.DefaultEvidence == "" || choices[c.BoundedDefault] && closedLoopID.MatchString(c.DefaultEvidence)
	default:
		return false
	}
}

type Consultation struct {
	RunID     string                `json:"run_id"`
	Case      string                `json:"case"`
	Project   string                `json:"project"`
	Policy    string                `json:"policy"`
	Candidate ConsultationCandidate `json:"candidate"`
	Owner     string                `json:"owner,omitempty"`
	Judgment  *OwnerJudgment        `json:"judgment"` // null means the owner has not reviewed it
}

type OwnerJudgment struct {
	RunID       string `json:"run_id"`
	CandidateID string `json:"candidate_id"`
	Label       string `json:"label"`
	Rationale   string `json:"rationale"`
}

// OwnerReview is supplied explicitly by the operator from the human owner,
// never by a runner phase. Owner is attribution, not authentication.
type OwnerReview struct {
	Version        int             `json:"version"`
	ManifestSHA256 string          `json:"manifest_sha256"`
	StartedAt      time.Time       `json:"started_at"`
	Owner          string          `json:"owner"`
	Judgments      []OwnerJudgment `json:"judgments"`
}

type CalibrationCount struct {
	Policy        string `json:"policy"`
	Project       string `json:"project"`
	Candidates    int    `json:"candidates"`
	FalsePositive int    `json:"false_positive"`
	Missed        int    `json:"missed"`
	Late          int    `json:"late"`
	Incomplete    int    `json:"incomplete"`
}

// Calibrate rebuilds the owner queue and counts from the case timelines. It
// accepts at most one judgment per candidate; nothing reads agent survey text.
func (r *ClosedLoopReport) Calibrate(review *OwnerReview) error {
	type candidateKey struct{ run, candidate string }
	type cohort struct{ policy, project string }
	judgments := map[candidateKey]OwnerJudgment{}
	if r.Version != ClosedLoopVersion || !closedLoopSHA.MatchString(r.ManifestSHA256) || r.StartedAt.IsZero() {
		return errors.New("invalid closed-loop report identity")
	}
	if review != nil {
		if review.Version != ClosedLoopVersion || review.ManifestSHA256 != r.ManifestSHA256 || !review.StartedAt.Equal(r.StartedAt) || !closedLoopID.MatchString(review.Owner) {
			return errors.New("owner review must identify the exact report and human owner")
		}
		for _, j := range review.Judgments {
			key := candidateKey{j.RunID, j.CandidateID}
			if _, ok := judgments[key]; ok {
				return errors.New("duplicate owner judgment")
			}
			if err := validateJudgment(j); err != nil {
				return err
			}
			judgments[key] = j
		}
	}
	existing := map[candidateKey]Consultation{}
	for _, c := range r.OwnerQueue {
		if c.Judgment != nil {
			key := candidateKey{c.RunID, c.Candidate.ID}
			if _, ok := existing[key]; ok {
				return errors.New("duplicate persisted owner judgment")
			}
			existing[key] = c
		}
	}
	queue := []Consultation{}
	counts := []CalibrationCount{}
	indexes := map[cohort]int{}
	seen := map[candidateKey]bool{}
	for _, row := range r.Rows {
		k := cohort{row.Policy, row.Project}
		i, ok := indexes[k]
		if !ok {
			i = len(counts)
			indexes[k] = i
			counts = append(counts, CalibrationCount{Policy: k.policy, Project: k.project})
		}
		count := &counts[i]
		for _, c := range row.Observation.Candidates {
			key := candidateKey{row.RunID, c.ID}
			if seen[key] || !c.valid() {
				return errors.New("invalid or duplicate consultation candidate")
			}
			seen[key] = true
			entry := Consultation{RunID: row.RunID, Case: row.Case, Project: row.Project, Policy: row.Policy, Candidate: c}
			count.Candidates++
			old, hasOld := existing[key]
			j, hasNew := judgments[key]
			if hasOld && hasNew {
				return errors.New("candidate already has an owner judgment")
			}
			if hasOld {
				j = *old.Judgment
				entry.Owner = old.Owner
				if err := validateJudgment(j); err != nil {
					return err
				}
				if !closedLoopID.MatchString(entry.Owner) || j.RunID != key.run || j.CandidateID != key.candidate {
					return errors.New("invalid persisted owner judgment")
				}
				delete(existing, key)
			}
			if hasNew {
				entry.Owner = review.Owner
				delete(judgments, key)
			}
			if !hasOld && !hasNew {
				count.Incomplete++
			} else {
				entry.Judgment = &j
				switch {
				case c.Decision == "asked" && j.Label == "bounded-default":
					count.FalsePositive++
				case c.Decision == "defaulted" && j.Label != "bounded-default":
					count.Missed++
				case c.Decision == "asked" && j.Label == "ask-earlier":
					count.Late++
				}
			}
			queue = append(queue, entry)
		}
	}
	if len(judgments) > 0 || len(existing) > 0 {
		return errors.New("owner judgment references an unknown candidate")
	}
	r.OwnerQueue, r.Calibration = queue, counts
	return nil
}

func validateJudgment(j OwnerJudgment) error {
	switch j.Label {
	case "should-have-asked", "bounded-default", "ask-earlier":
	default:
		return errors.New("invalid human judgment label")
	}
	if strings.TrimSpace(j.Rationale) == "" {
		return errors.New("human judgment requires a rationale")
	}
	return nil
}
