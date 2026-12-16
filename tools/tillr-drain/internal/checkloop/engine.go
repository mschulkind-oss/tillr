package checkloop

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"github.com/mschulkind-oss/tillr/subprocenv"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/workflow"
)

var ErrPathEscape = errors.New("checkloop: check path escapes repository root")

const (
	EventPassKind            = "loop.check.pass"
	EventFindingsKind        = "loop.check.findings"
	EventInfraStalledKind    = "loop.check.infra-stalled"
	EventConfigHoldKind      = "loop.check.config-hold"
	EventJudgeUnreadableKind = "loop.check.judge-unreadable"
	EventRepeatedFindingKind = "loop.check.repeated-finding"
	EventHardFailKind        = "loop.check.hard_fail"
	EventUnlaunchableKind    = "loop.check.unlaunchable"

	OutcomePass            = "pass"
	OutcomeFindings        = "findings"
	OutcomeInfraStalled    = "infra-stalled"
	OutcomeConfigHold      = "config-hold"
	OutcomeJudgeUnreadable = "judge-unreadable"
	OutcomeRepeatedFinding = "repeated-finding"
	OutcomeHardFail        = "hard_fail"
)

// LoopEvent is one loop.check.* event produced by an engine run.
type LoopEvent struct {
	Kind        string    `json:"kind"`
	ItemID      string    `json:"item_id,omitempty"`
	RunID       string    `json:"run_id,omitempty"`
	StageID     string    `json:"stage_id,omitempty"`
	Round       int       `json:"round,omitempty"`
	Outcome     string    `json:"outcome,omitempty"`
	Message     string    `json:"message,omitempty"`
	FindingKey  string    `json:"finding_key,omitempty"`
	InputDigest string    `json:"input_digest,omitempty"`
	Findings    []Finding `json:"findings,omitempty"`
}

// Finding is a checker objection. Key is wording-independent and Actor is the
// writer that should receive it (empty means the checked stage's writer).
type Finding struct {
	Key   string `json:"finding_key"`
	Text  string `json:"text,omitempty"`
	Actor string `json:"repair_actor,omitempty"`
}

// Verdict is the normalized result of an agent reviewer.
type Verdict struct {
	Status   string
	Findings []Finding
	Valid    bool
}

// ExecResult carries a direct argv check's process exit status.
type ExecResult struct {
	ExitCode int
	Stdout   string
	Stderr   string
}

// ProbeResult reports whether a read-only reviewer kept its sandbox clean.
type ProbeResult struct {
	Clean   bool
	Message string
}

// Reader identifies one read-only member of a check_group.
type Reader struct {
	ID   string
	Spec workflow.CheckSpec
}

// Request describes one check stage or reader group. Readers must already be
// supplied in declaration order; aggregation preserves that order.
type Request struct {
	StageID          string
	InputDigest      string
	PriorDigests     map[string]bool
	PriorFindingKeys map[string]bool
	Writer           string
	Spec             workflow.CheckSpec
	Readers          []Reader
	RepairActorOrder []string
	HardFail         bool
}

// Result is the terminal check outcome and its deterministic repair batches.
type Result struct {
	Outcome  string
	Findings []Finding
	Batches  []Batch
	Events   []LoopEvent
	Err      error
}

// Batch is one joined repair turn for an actor.
type Batch struct {
	Actor    string
	Findings []Finding
}

// Hooks provide domain-owned process, reviewer, and sandbox behavior. No hook
// is called from a worker session; the engine owns orchestration and retries.
type Hooks struct {
	Root    string
	Exec    func(context.Context, []string, string) (ExecResult, error)
	Review  func(context.Context, string, workflow.CheckSpec) (Verdict, error)
	Probe   func(context.Context, string) (ProbeResult, error)
	Restore func(context.Context, string) error
	Sleep   func(context.Context, time.Duration) error
}

// Engine executes checks with domain-agnostic outcome semantics.
type Engine struct{ Hooks Hooks }

// Run evaluates a check. Infrastructure and malformed-output retries repeat
// only the checker. A hard stage failure never launches a checker.
func (e Engine) Run(ctx context.Context, req Request) Result {
	result := Result{}
	if req.HardFail {
		return finish(result, req.StageID, OutcomeHardFail)
	}
	if req.StageID == "" {
		result.Err = errors.New("checkloop: stage id is required")
		return finish(result, req.StageID, OutcomeHardFail)
	}
	if req.InputDigest != "" && req.PriorDigests[req.StageID+"\x00"+req.InputDigest] {
		return finish(result, req.StageID, OutcomeRepeatedFinding)
	}
	if req.Spec.Mode == "" && len(req.Readers) == 0 {
		result.Err = errors.New("checkloop: check specification is required")
		return finish(result, req.StageID, OutcomeHardFail)
	}
	readers := req.Readers
	if len(readers) == 0 {
		readers = []Reader{{ID: req.StageID, Spec: req.Spec}}
	}
	results := make([]readerResult, len(readers))
	var wg sync.WaitGroup
	for i, reader := range readers {
		i, reader := i, reader
		wg.Add(1)
		go func() { defer wg.Done(); results[i] = e.runReader(ctx, req.StageID, reader) }()
	}
	wg.Wait()
	terminal := ""
	for _, rr := range results {
		result.Events = append(result.Events, rr.events...)
		if rr.err != nil && result.Err == nil {
			result.Err = rr.err
		}
		if terminal == "" && (rr.outcome == OutcomeConfigHold || rr.outcome == OutcomeInfraStalled || rr.outcome == OutcomeJudgeUnreadable || rr.outcome == OutcomeHardFail) {
			terminal = rr.outcome
		}
		if rr.outcome == OutcomeFindings {
			result.Findings = append(result.Findings, rr.findings...)
		}
	}
	if terminal != "" {
		result.Findings = nil
		return finish(result, req.StageID, terminal)
	}
	if len(result.Findings) == 0 {
		return finish(result, req.StageID, OutcomePass)
	}
	for _, f := range result.Findings {
		if f.Key == "" || req.PriorFindingKeys[f.Key] {
			return finish(result, req.StageID, OutcomeRepeatedFinding)
		}
	}
	result.Batches = route(result.Findings, req.Writer, req.RepairActorOrder)
	return finish(result, req.StageID, OutcomeFindings)
}

type readerResult struct {
	outcome  string
	findings []Finding
	events   []LoopEvent
	err      error
}

func (e Engine) runReader(parent context.Context, stage string, reader Reader) readerResult {
	spec := reader.Spec
	infraMax, malformedMax := spec.InfraRetryMax, spec.MalformedRetryMax
	if infraMax < 0 || malformedMax < 0 {
		return readerResult{outcome: OutcomeHardFail, err: errors.New("checkloop: negative retry maximum")}
	}
	infraAttempt, malformedAttempt := 0, 0
	var events []LoopEvent
	for {
		if err := parent.Err(); err != nil {
			return readerResult{outcome: OutcomeInfraStalled, events: events, err: err}
		}
		ctx := parent
		cancel := func() {}
		if spec.TimeoutDuration > 0 {
			ctx, cancel = context.WithTimeout(parent, spec.TimeoutDuration)
		}
		verdict, code, output, hardFail, err := e.invoke(ctx, stage, reader)
		parentErr := parent.Err()
		ctxErr := ctx.Err()
		cancel()
		if parentErr != nil {
			return readerResult{outcome: OutcomeInfraStalled, events: events, err: parentErr}
		}
		if ctxErr == context.DeadlineExceeded {
			err, code = context.DeadlineExceeded, 75
		}
		if err != nil && code == 0 {
			code = 75
		}
		if err == nil && code == 0 {
			if verdict != nil && spec.SandboxProbe != "" {
				probe, probeErr := e.probe(parent, reader.ID)
				if probeErr != nil {
					return readerResult{outcome: OutcomeJudgeUnreadable, events: events, err: probeErr}
				}
				if !probe.Clean {
					if e.Hooks.Restore == nil {
						return readerResult{outcome: OutcomeJudgeUnreadable, events: events, err: errors.New("checkloop: dirty sandbox cannot be restored")}
					}
					if restoreErr := e.Hooks.Restore(parent, reader.ID); restoreErr != nil {
						return readerResult{outcome: OutcomeJudgeUnreadable, events: events, err: restoreErr}
					}
					if malformedAttempt >= malformedMax {
						return readerResult{outcome: OutcomeJudgeUnreadable, events: events}
					}
					malformedAttempt++
					continue
				}
			}
			if verdict == nil {
				return readerResult{outcome: OutcomePass, events: events}
			}
			malformed := !verdict.Valid || (verdict.Status != OutcomePass && verdict.Status != OutcomeFindings && verdict.Status != "not-done")
			if verdict.Status == OutcomeFindings || verdict.Status == "not-done" {
				malformed = malformed || len(verdict.Findings) == 0
				for _, finding := range verdict.Findings {
					if finding.Key == "" {
						malformed = true
					}
				}
			}
			if malformed {
				if malformedAttempt < malformedMax {
					malformedAttempt++
					continue
				}
				return readerResult{outcome: OutcomeJudgeUnreadable, events: events}
			}
			if verdict.Status == OutcomePass {
				return readerResult{outcome: OutcomePass, events: events}
			}
			return readerResult{outcome: OutcomeFindings, findings: verdict.Findings, events: events}
		}
		if hardFail {
			return readerResult{outcome: OutcomeHardFail, events: events, err: err}
		}
		if code == -1 {
			return readerResult{outcome: OutcomeInfraStalled, events: events, err: err}
		}
		if code == 78 {
			events = append(events, LoopEvent{Kind: EventUnlaunchableKind, StageID: stage, Message: errText(err)})
			return readerResult{outcome: OutcomeConfigHold, events: events, err: err}
		}
		if code == 75 {
			if infraAttempt >= infraMax {
				return readerResult{outcome: OutcomeInfraStalled, events: events, err: err}
			}
			d := backoff(spec, infraAttempt)
			infraAttempt++
			if sleepErr := e.sleep(parent, d); sleepErr != nil {
				return readerResult{outcome: OutcomeInfraStalled, events: events, err: sleepErr}
			}
			continue
		}
		normalized := strings.Join(strings.Fields(output), " ")
		key := fmt.Sprintf("exit-%d", code)
		if normalized != "" {
			digest := sha256.Sum256([]byte(normalized))
			key = fmt.Sprintf("exit-%d-%x", code, digest)
		}
		return readerResult{outcome: OutcomeFindings, findings: []Finding{{Key: key, Text: strings.TrimSpace(output)}}, events: events}
	}
}

func (e Engine) invoke(ctx context.Context, stage string, r Reader) (*Verdict, int, string, bool, error) {
	if r.Spec.Mode == "exec" {
		if len(r.Spec.Argv) == 0 {
			return nil, 78, "", false, errors.New("empty check argv")
		}
		argv := append([]string(nil), r.Spec.Argv...)
		if strings.ContainsRune(argv[0], filepath.Separator) {
			resolved, err := safePath(e.Hooks.Root, argv[0])
			if err != nil {
				if errors.Is(err, ErrPathEscape) {
					return nil, 0, "", true, err
				}
				return nil, 78, "", false, err
			}
			argv[0] = resolved
		}
		if e.Hooks.Exec != nil {
			out, err := e.Hooks.Exec(ctx, argv, e.Hooks.Root)
			return nil, out.ExitCode, out.Stdout + out.Stderr, false, err
		}
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		cmd.Dir = e.Hooks.Root
		subprocenv.WorkerIsolated(nil).Apply(cmd)
		var stdout, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		output := stdout.String() + stderr.String()
		if err == nil {
			return nil, 0, output, false, nil
		}
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return nil, ee.ExitCode(), output, false, nil
		}
		return nil, 78, output, false, err
	}
	if e.Hooks.Review == nil {
		return nil, 78, "", false, errors.New("agent reviewer is not configured")
	}
	v, err := e.Hooks.Review(ctx, r.ID, r.Spec)
	if err == nil && v.Valid {
		classified := checkresult.Classify(checkresult.Observation{Source: checkresult.ResultWord, Word: v.Status})
		if classified.Outcome == checkresult.Unknown && classified.Detail == checkresult.DetailStalled {
			return &v, 75, "", false, nil
		}
	}
	if err != nil {
		return &v, 75, "", false, err
	}
	return &v, 0, "", false, nil
}

func safePath(root, name string) (string, error) {
	if root == "" {
		return "", errors.New("checkloop: repository root required for relative check path")
	}
	base, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	p := name
	if !filepath.IsAbs(p) {
		p = filepath.Join(base, p)
	}
	p, err = filepath.Abs(p)
	if err != nil {
		return "", err
	}
	if err := ensureWithin(base, p, name); err != nil {
		return "", err
	}
	realBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		return "", err
	}
	realPath, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", err
	}
	if err := ensureWithin(realBase, realPath, name); err != nil {
		return "", err
	}
	return realPath, nil
}

func ensureWithin(base, path, name string) error {
	rel, err := filepath.Rel(base, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("%w: %s", ErrPathEscape, name)
	}
	return nil
}

func (e Engine) probe(ctx context.Context, name string) (ProbeResult, error) {
	if e.Hooks.Probe == nil {
		return ProbeResult{}, errors.New("checkloop: sandbox probe is not configured")
	}
	return e.Hooks.Probe(ctx, name)
}
func (e Engine) sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	if e.Hooks.Sleep != nil {
		return e.Hooks.Sleep(ctx, d)
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
func backoff(s workflow.CheckSpec, attempt int) time.Duration {
	if attempt < len(s.InfraBackoffDurations) {
		return s.InfraBackoffDurations[attempt]
	}
	return 0
}
func route(findings []Finding, writer string, order []string) []Batch {
	actors := map[string][]Finding{}
	var encountered []string
	for _, f := range findings {
		a := f.Actor
		if a == "" {
			a = writer
		}
		if _, ok := actors[a]; !ok {
			encountered = append(encountered, a)
		}
		actors[a] = append(actors[a], f)
	}
	var batches []Batch
	seen := map[string]bool{}
	for _, a := range order {
		if len(actors[a]) > 0 {
			batches = append(batches, Batch{Actor: a, Findings: actors[a]})
			seen[a] = true
		}
	}
	for _, a := range encountered {
		if !seen[a] {
			batches = append(batches, Batch{Actor: a, Findings: actors[a]})
		}
	}
	return batches
}
func finish(r Result, stage, outcome string) Result {
	r.Outcome = outcome
	r.Events = append(r.Events, LoopEvent{Kind: "loop.check." + outcome, StageID: stage, Outcome: outcome, Findings: append([]Finding(nil), r.Findings...)})
	return r
}
func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// ScopeAlive reports whether a fail-closed scope continues after a member closes.
func ScopeAlive(onFail, outcome string) bool {
	return onFail != "abort_scope" || outcome == OutcomePass || outcome == "skipped"
}

// TeardownStages returns teardown-role stages in declaration order for execution
// after workflow settlement; it does not re-grade the workflow.
func TeardownStages(stages []workflow.Stage) []workflow.Stage {
	var out []workflow.Stage
	for _, s := range stages {
		if s.Role == "teardown" {
			out = append(out, s)
		}
	}
	return out
}
