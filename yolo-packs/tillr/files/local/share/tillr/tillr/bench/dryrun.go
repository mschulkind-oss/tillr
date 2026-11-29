package bench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/settings"
)

// Dry-run outcomes, as dry-run.json records them.
const (
	OutcomeReproduced = "reproduced" // the replay root's gate passed the original change
	OutcomeDropped    = "dropped"    // the task is not eligible for replay
)

// Check results in dry-run.json. A check that could not judge is never a pass.
const (
	CheckPass   = "pass"
	CheckFail   = "fail"
	CheckNotRun = "not-run"
)

// GateRequest is what a gate runner is given: the replay worktree with the candidate
// checked out, and the range the gate judges.
type GateRequest struct {
	Worktree string // the lane worktree, HEAD at Head
	Base     string // base_sha
	Head     string // the candidate commit
	Logs     string // a directory the gate may write check logs into
	TaskID   string
	Lane     string
	// Env is the environment the gate runs in; it carries GIT_CEILING_DIRECTORIES.
	Env []string
}

// GateRunner runs the starting commit's gate against (Base, Head) and answers the
// gate.verdict record it produced (an envelope or a bare payload). A runner that could not
// judge answers an error; a failing verdict is not an error.
type GateRunner func(ctx context.Context, req GateRequest) ([]byte, error)

// DryRunOptions carries what a dry run cannot read from the records.
type DryRunOptions struct {
	// Gate runs the gate. Nil runs `tillr-gate` the way the loop does.
	Gate GateRunner
	// GateBin names the tillr-gate binary the default runner runs; empty is "tillr-gate".
	GateBin string
	// StoreBin names the tillr-store binary that creates the replay store; empty is "tillr-store".
	StoreBin string
	// Now stamps the default runner's change record; nil is time.Now.
	Now func() time.Time
}

// CheckOutcome is one gate check as a dry run classifies it.
type CheckOutcome struct {
	ID     string `json:"check_id"`
	Result string `json:"result"` // pass, fail or not-run
	Reason string `json:"reason,omitempty"`
}

// DryRunRecord is <task>/dry-run.json.
type DryRunRecord struct {
	TaskID                 string         `json:"task_id"`
	Outcome                string         `json:"outcome"`
	Reasons                []string       `json:"reasons,omitempty"`
	BaseSHA                string         `json:"base_sha,omitempty"`
	CandidateHead          string         `json:"candidate_head,omitempty"`
	CandidateTree          string         `json:"candidate_tree,omitempty"`
	GatedTree              string         `json:"gated_tree"`
	TreeMatch              bool           `json:"tree_match"`
	RecordedRegistryDigest string         `json:"recorded_registry_digest"`
	ExecutedRegistryDigest string         `json:"executed_registry_digest,omitempty"`
	RegistryMatch          bool           `json:"registry_match"`
	GateResult             string         `json:"gate_result,omitempty"`
	Checks                 []CheckOutcome `json:"checks,omitempty"`
}

// DryRun stages a disposable replay root for each task under records (all frozen tasks
// when ids is empty), applies the original change, verifies its tree, runs the gate, and
// writes <records>/<task>/dry-run.json. No model runs. Each replay root is deleted when
// its task finishes, fails or is cancelled. A task that cannot be replayed is recorded as
// dropped, not as an error; an error is a records problem or a cancellation.
func DryRun(ctx context.Context, records, scratch string, ids []string, opt DryRunOptions) ([]DryRunRecord, error) {
	if len(ids) == 0 {
		var err error
		if ids, err = frozenTasks(records); err != nil {
			return nil, err
		}
	}
	var out []DryRunRecord
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		rec, err := dryRunOne(ctx, records, scratch, id, opt)
		if err != nil {
			return out, fmt.Errorf("task %s: %w", id, err)
		}
		out = append(out, rec)
	}
	return out, nil
}

func frozenTasks(records string) ([]string, error) {
	entries, err := os.ReadDir(records)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if _, err := os.Stat(filepath.Join(records, e.Name(), "sealed", "meta.json")); err == nil {
			ids = append(ids, e.Name())
		}
	}
	sort.Strings(ids)
	return ids, nil
}

func dryRunOne(ctx context.Context, records, scratch, id string, opt DryRunOptions) (rec DryRunRecord, err error) {
	task := filepath.Join(records, id)
	rec = DryRunRecord{TaskID: id, Outcome: OutcomeDropped}
	var meta Meta
	raw, err := os.ReadFile(filepath.Join(task, "sealed", "meta.json"))
	if err != nil {
		return rec, missing("sealed/meta.json", err)
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return rec, fmt.Errorf("sealed/meta.json: %w", err)
	}
	rec.GatedTree, rec.RecordedRegistryDigest = meta.GatedTree, meta.RegistryDigest

	drop := func(format string, a ...any) (DryRunRecord, error) {
		if cerr := ctx.Err(); cerr != nil {
			return rec, cerr
		}
		rec.Outcome = OutcomeDropped
		rec.Reasons = append(rec.Reasons, fmt.Sprintf(format, a...))
		return rec, writeDryRun(task, rec)
	}

	root, err := StageReplayRoot(ctx, filepath.Join(task, "inputs"), scratch, id, opt.StoreBin)
	if root != nil {
		defer root.Remove()
	}
	if err != nil {
		return drop("the replay root could not be staged: %v", err)
	}
	rec.BaseSHA = root.BaseSHA

	// The original change becomes a local candidate commit.
	patch := filepath.Join(task, "sealed", "change.patch")
	ident, err := commitIdentity(ctx, scratch)
	if err != nil {
		return drop("%v", err)
	}
	if _, err := git(ctx, root.Worktree, nil, nil, "apply", "--index", "--binary", patch); err != nil {
		return drop("sealed/change.patch does not apply to base_sha: %v", err)
	}
	if _, err := git(ctx, root.Worktree, ident, nil, "commit", "-q", "--allow-empty", "-m", "replay: the original change"); err != nil {
		return drop("the candidate commit failed: %v", err)
	}
	head, err := git(ctx, root.Worktree, nil, nil, "rev-parse", "HEAD")
	if err != nil {
		return drop("%v", err)
	}
	tree, err := git(ctx, root.Worktree, nil, nil, "rev-parse", "HEAD^{tree}")
	if err != nil {
		return drop("%v", err)
	}
	rec.CandidateHead, rec.CandidateTree = strings.TrimSpace(string(head)), strings.TrimSpace(string(tree))
	rec.TreeMatch = rec.CandidateTree == meta.GatedTree && meta.GatedTree != ""
	if !rec.TreeMatch {
		return drop("the candidate's tree %s is not the recorded gated_tree %q", rec.CandidateTree, meta.GatedTree)
	}

	// The starting commit's gate, with Git kept from finding any repository above the root.
	gate := opt.Gate
	if gate == nil {
		gate = opt.tillrGate
	}
	verdictRaw, err := gate(ctx, GateRequest{
		Worktree: root.Worktree, Base: root.BaseSHA, Head: rec.CandidateHead,
		Logs:   filepath.Join(root.Dir, ".tillr", "gate-logs"),
		TaskID: id, Lane: root.Lane,
		Env: []string{"GIT_CEILING_DIRECTORIES=" + filepath.Dir(root.Dir)},
	})
	if err != nil {
		return drop("the gate could not judge: %v", err)
	}
	verdict, err := parseGateVerdict(verdictRaw)
	if err != nil {
		return drop("the gate's verdict could not be read: %v", err)
	}
	rec.GateResult = verdict.Result
	rec.ExecutedRegistryDigest = verdict.RegistryDigest
	rec.RegistryMatch = verdict.RegistryDigest != "" && verdict.RegistryDigest == meta.RegistryDigest
	var failed []string
	for _, c := range verdict.Checks {
		oc := classifyCheck(c)
		rec.Checks = append(rec.Checks, oc)
		if oc.Result == CheckFail {
			failed = append(failed, oc.ID)
		}
	}
	if err := ctx.Err(); err != nil {
		return rec, err
	}
	if len(failed) > 0 {
		rec.Reasons = append(rec.Reasons, "gate checks failed in isolation: "+strings.Join(failed, ", "))
	}
	if len(failed) == 0 && !passingResult(verdict.Result) {
		rec.Reasons = append(rec.Reasons, fmt.Sprintf("the gate's result was %q, not a pass", verdict.Result))
	}
	if !rec.RegistryMatch {
		rec.Reasons = append(rec.Reasons, fmt.Sprintf("the executed check registry digest %q is not the recorded %q", verdict.RegistryDigest, meta.RegistryDigest))
	}
	if len(rec.Reasons) == 0 {
		rec.Outcome = OutcomeReproduced
	}
	return rec, writeDryRun(task, rec)
}

func passingResult(r string) bool { return r == "pass" || r == "pass-inherited" }

// gateVerdict is the part of a gate.verdict payload a dry run reads.
type gateVerdict struct {
	RegistryDigest string      `json:"registry_digest"`
	Result         string      `json:"result"`
	Checks         []gateCheck `json:"checks"`
}

type gateCheck struct {
	CheckID      string `json:"check_id"`
	Result       string `json:"result"`
	LastLine     string `json:"last_output_line"`
	MissingNeeds []struct {
		Need    string `json:"need"`
		Command string `json:"command"`
	} `json:"missing_needs"`
}

func parseGateVerdict(raw []byte) (gateVerdict, error) {
	var probe struct {
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return gateVerdict{}, err
	}
	if len(probe.Payload) > 0 {
		raw = probe.Payload
	}
	var v gateVerdict
	if err := json.Unmarshal(raw, &v); err != nil {
		return gateVerdict{}, err
	}
	if v.Result == "" {
		return gateVerdict{}, errors.New("the verdict has no result")
	}
	return v, nil
}

// classifyCheck maps a gate check's result word onto pass, fail and not-run. A check that
// lacked an input, was skipped or disabled, or whose judge could not run is not-run with
// the reason; it is never a pass, and it is not a failure of the change either.
func classifyCheck(c gateCheck) CheckOutcome {
	oc := CheckOutcome{ID: c.CheckID}
	switch r := c.Result; {
	case r == "pass" || r == "pass-inherited":
		oc.Result = CheckPass
	case r == "fail":
		oc.Result = CheckFail
		oc.Reason = c.LastLine
	case r == "unavailable":
		oc.Result = CheckNotRun
		var needs []string
		for _, n := range c.MissingNeeds {
			needs = append(needs, n.Need)
		}
		oc.Reason = "unavailable: missing " + strings.Join(needs, ", ")
		if len(needs) == 0 {
			oc.Reason = "unavailable: an input the replay root does not have"
		}
	case strings.HasPrefix(r, "skipped"), r == "disabled", r == "error", r == "stalled", r == "over-budget":
		oc.Result = CheckNotRun
		oc.Reason = r
		if c.LastLine != "" {
			oc.Reason += ": " + c.LastLine
		}
	case r == "inherited":
		oc.Result = CheckNotRun
		oc.Reason = "inherited: failed on the trunk tip as well"
	default:
		oc.Result = CheckFail
		oc.Reason = "unrecognized result " + r
	}
	return oc
}

func writeDryRun(task string, rec DryRunRecord) error {
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(task, ".dry-run.json.tmp")
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(task, "dry-run.json"))
}

// commitIdentity reads the identity Git config states and answers it as the environment
// for a commit. It never invents one: an environment without an identity is a setup fault.
func commitIdentity(ctx context.Context, dir string) ([]string, error) {
	get := func(key string) string {
		b, err := git(ctx, dir, nil, nil, "config", "--get", key)
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(b))
	}
	name, email := get("user.name"), get("user.email")
	if name == "" || email == "" {
		return nil, errors.New("git config states no user.name and user.email; a candidate commit needs the repository's identity, which this tool reads and never types")
	}
	return []string{
		"GIT_AUTHOR_NAME=" + name, "GIT_AUTHOR_EMAIL=" + email,
		"GIT_COMMITTER_NAME=" + name, "GIT_COMMITTER_EMAIL=" + email,
	}, nil
}

// tillrGate is the default gate runner: the loop's three steps (`change`, `plan`, `run`)
// in the replay worktree, with the checks directory the starting commit's .tillr.toml names.
func (o DryRunOptions) tillrGate(ctx context.Context, req GateRequest) ([]byte, error) {
	bin := o.GateBin
	if bin == "" {
		bin = "tillr-gate"
	}
	now := time.Now
	if o.Now != nil {
		now = o.Now
	}
	checks, err := settings.ReadChecksDir(req.Worktree)
	if err != nil {
		return nil, err
	}
	out := filepath.Join(filepath.Dir(req.Logs), "gate-records")
	if err := os.MkdirAll(out, 0o755); err != nil {
		return nil, err
	}
	changeRec, planRec, verdictRec := filepath.Join(out, "change.json"), filepath.Join(out, "plan.json"), filepath.Join(out, "verdict.json")
	step := func(args ...string) (int, error) {
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Dir = req.Worktree
		cmd.Env = append(gitEnv(), req.Env...)
		var errb bytes.Buffer
		cmd.Stderr = &errb
		cmd.Stdout = &errb
		err := cmd.Run()
		var ee *exec.ExitError
		switch {
		case err == nil:
			return 0, nil
		case errors.As(err, &ee):
			return ee.ExitCode(), fmt.Errorf("%s %s exited %d: %s", bin, args[0], ee.ExitCode(), lastLines(errb.String(), 8))
		}
		return -1, err
	}
	if _, err := step("change", "--item", req.TaskID, "--lane", req.Lane, "--run", "replay-"+req.TaskID,
		"--worktree", req.Worktree, "--base", req.Base, "--head", req.Head,
		"--now", now().UTC().Format(time.RFC3339), "--output", changeRec); err != nil {
		return nil, err
	}
	if _, err := step("plan", "--registry", filepath.Join(req.Worktree, filepath.FromSlash(checks)),
		"--input", changeRec, "--output", planRec, "--root", req.Worktree); err != nil {
		return nil, err
	}
	// A red verdict exits non-zero but still writes its record: the record is the answer.
	_, runErr := step("run", "--input", planRec, "--worktree", req.Worktree, "--output", verdictRec,
		"--logs", filepath.Join(out, "check-logs"), "--gate", bin,
		"--gate-arg", "change-gate", "--gate-arg", "--base", "--gate-arg", req.Base,
		"--gate-arg", "--head", "--gate-arg", req.Head, "--gate-arg", "--runner", "--gate-arg", bin,
		"--gate-arg", "--logs", "--gate-arg", req.Logs)
	b, readErr := os.ReadFile(verdictRec)
	if readErr != nil {
		if runErr != nil {
			return nil, runErr
		}
		return nil, readErr
	}
	return b, nil
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " | ")
}
