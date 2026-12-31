package bench

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"
)

var ErrPiProvider = errors.New("Pi assistant ended with provider error")

type PiSession struct {
	Input, Output, CacheRead, CacheWrite, TotalTokens int64
	CostUSD                                           float64
	Text, StopReason                                  string
	hasTokens, hasCost, incomplete                    bool
}

// ParsePiSessionJSONL counts persisted assistant messages, not duplicated RPC events.
// A malformed record returns measurements from complete records preceding it.
func ParsePiSessionJSONL(r io.Reader) (PiSession, error) {
	var session PiSession
	reader := bufio.NewReader(r)
	for {
		line, err := reader.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var entry struct {
				Type    string
				Message struct {
					Role, StopReason string
					Content          []struct{ Type, Text string }
					Usage            *struct {
						Input, Output, CacheRead, CacheWrite int64
						TotalTokens                          *int64
						Cost                                 *struct{ Total *float64 }
					}
				}
			}
			if decodeErr := json.Unmarshal(line, &entry); decodeErr != nil {
				return session, fmt.Errorf("invalid Pi session record: %w", decodeErr)
			}
			if entry.Type == "message" && entry.Message.Role == "assistant" {
				msg := entry.Message
				session.StopReason = msg.StopReason
				var text strings.Builder
				for _, c := range msg.Content {
					if c.Type == "text" {
						text.WriteString(c.Text)
					}
				}
				session.Text = text.String()
				u := msg.Usage
				// Provider error/abort records can carry a fabricated all-zero usage.
				if u == nil || (msg.StopReason == "error" || msg.StopReason == "aborted") &&
					u.Input == 0 && u.Output == 0 && u.CacheRead == 0 && u.CacheWrite == 0 &&
					(u.TotalTokens == nil || *u.TotalTokens == 0) && (u.Cost == nil || u.Cost.Total == nil || *u.Cost.Total == 0) {
					session.incomplete = true
				} else {
					type delta struct {
						total *int64
						n     int64
					}
					sums := []delta{
						{&session.Input, u.Input}, {&session.Output, u.Output}, {&session.CacheRead, u.CacheRead}, {&session.CacheWrite, u.CacheWrite},
					}
					if u.TotalTokens != nil {
						sums = append(sums, delta{&session.TotalTokens, *u.TotalTokens})
					}
					for _, sum := range sums {
						if sum.n < 0 || sum.n > math.MaxInt64-*sum.total {
							return session, errors.New("invalid Pi token usage")
						}
					}
					for _, sum := range sums {
						*sum.total += sum.n
					}
					session.hasTokens = session.hasTokens || u.TotalTokens != nil
					if u.TotalTokens == nil || u.Cost == nil || u.Cost.Total == nil {
						session.incomplete = true
					}
					if u.Cost != nil && u.Cost.Total != nil {
						cost := *u.Cost.Total
						if cost < 0 || math.IsInf(session.CostUSD+cost, 0) {
							return session, errors.New("invalid Pi cost")
						}
						session.CostUSD += cost
						session.hasCost = true
					}
				}
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return session, err
		}
	}
	if session.StopReason == "error" {
		return session, ErrPiProvider
	}
	return session, nil
}

// ExtractStructuredAction accepts a JSON object or a fenced JSON object in prose.
// Repeated identical blocks are harmless; conflicting blocks or duplicate keys are not.
func ExtractStructuredAction(text string) (map[string]json.RawMessage, error) {
	text = strings.TrimSpace(text)
	if strings.HasPrefix(text, "{") {
		return decodeActionObject(text)
	}
	var blocks []string
	var block strings.Builder
	inJSON, inOther := false, false
	for line := range strings.SplitSeq(text, "\n") {
		switch trimmed := strings.TrimSpace(line); {
		case inOther:
			if trimmed == "```" {
				inOther = false
			}
		case inJSON:
			if trimmed == "```" {
				blocks = append(blocks, block.String())
				block.Reset()
				inJSON = false
			} else {
				block.WriteString(line)
				block.WriteByte('\n')
			}
		case trimmed == "```json":
			inJSON = true
		case strings.HasPrefix(trimmed, "```"):
			inOther = true
		}
	}
	if inJSON || len(blocks) == 0 {
		return nil, errors.New("expected a JSON object or a complete fenced JSON block")
	}
	var action map[string]json.RawMessage
	var previous any
	for _, block := range blocks {
		next, err := decodeActionObject(block)
		if err != nil {
			return nil, err
		}
		var canonical any
		d := json.NewDecoder(strings.NewReader(block))
		d.UseNumber()
		if err := d.Decode(&canonical); err != nil {
			return nil, err
		}
		if previous != nil && !reflect.DeepEqual(previous, canonical) {
			return nil, errors.New("conflicting fenced JSON action blocks")
		}
		action, previous = next, canonical
	}
	return action, nil
}

func decodeActionObject(text string) (map[string]json.RawMessage, error) {
	d := json.NewDecoder(strings.NewReader(text))
	scan := func() error {
		var value func() error
		value = func() error {
			token, err := d.Token()
			if err != nil {
				return err
			}
			switch token {
			case json.Delim('{'):
				seen := map[string]bool{}
				for d.More() {
					key, err := d.Token()
					if err != nil {
						return err
					}
					name, ok := key.(string)
					if !ok || seen[name] {
						return errors.New("duplicate or invalid JSON object key")
					}
					seen[name] = true
					if err := value(); err != nil {
						return err
					}
				}
			case json.Delim('['):
				for d.More() {
					if err := value(); err != nil {
						return err
					}
				}
			default:
				return nil
			}
			_, err = d.Token()
			return err
		}
		return value()
	}
	if err := scan(); err != nil {
		return nil, fmt.Errorf("invalid structured JSON action: %w", err)
	}
	var obj map[string]json.RawMessage
	if err := DecodeClosedLoopJSON(strings.NewReader(text), &obj); err != nil {
		return nil, fmt.Errorf("invalid structured JSON action: %w", err)
	}
	if len(obj) == 0 {
		return nil, errors.New("structured JSON action must be a nonempty object")
	}
	return obj, nil
}

type ClosedLoopFit struct {
	Fit string `json:"fit"`
}

type ClosedLoopAdapter struct {
	Pi       string
	Models   map[string]string
	ProofCmd []string
}

func ClosedLoopAdapterFromEnv() (ClosedLoopAdapter, error) {
	a := ClosedLoopAdapter{Pi: os.Getenv("TILLR_BENCH_PI"), Models: map[string]string{}}
	for _, role := range []string{"cold-fit", "review", "design", "tricky", "spike"} {
		a.Models[role] = os.Getenv("TILLR_BENCH_MODEL_" + strings.ToUpper(strings.ReplaceAll(role, "-", "_")))
	}
	if raw := os.Getenv("TILLR_BENCH_PROOF_CMD"); raw != "" {
		if err := DecodeClosedLoopJSON(strings.NewReader(raw), &a.ProofCmd); err != nil || !validProofCommand(a.ProofCmd) {
			return a, errors.New("TILLR_BENCH_PROOF_CMD must be a nonempty JSON argv array")
		}
	}
	return a, nil
}

func (a ClosedLoopAdapter) model(role, fallback string) string {
	if model := a.Models[role]; model != "" {
		return model
	}
	return fallback
}

type piSeatResult struct {
	session  PiSession
	timedOut bool
	err      error
}

func (a ClosedLoopAdapter) piSeat(ctx context.Context, dir, model, tools, prompt string) piSeatResult {
	ses, err := os.MkdirTemp("", "closed-loop-pi-")
	if err != nil {
		return piSeatResult{err: err}
	}
	defer os.RemoveAll(ses)
	pi := a.Pi
	if pi == "" {
		pi = "pi"
	}
	argv := []string{pi, "-p", "--mode", "json", "--session-dir", ses, "--model", model,
		"--no-extensions", "--no-skills", "--no-mcp", "--no-context-files", "--no-prompt-templates"}
	if tools == "" {
		argv = append(argv, "--no-tools")
	} else {
		argv = append(argv, "--tools", tools)
	}
	cmd := closedLoopProcess(ctx, dir, argv...)
	if strings.HasPrefix(strings.ToLower(path.Base(model)), "mai-") {
		cmd.Env = slices.DeleteFunc(cmd.Env, func(kv string) bool { return strings.HasPrefix(kv, "PI_CACHE_RETENTION=") })
	}
	cmd.Stdin = strings.NewReader(prompt)
	runErr := cmd.Run()
	var exit *exec.ExitError
	timedOut := ctx.Err() == context.DeadlineExceeded || errors.As(runErr, &exit) && exit.ExitCode() == 124
	files, err := filepath.Glob(filepath.Join(ses, "*.jsonl"))
	if err != nil || len(files) != 1 {
		if timedOut {
			return piSeatResult{timedOut: true}
		}
		return piSeatResult{err: errors.Join(runErr, errors.New("Pi did not persist exactly one session"))}
	}
	file, err := os.Open(files[0])
	if err != nil {
		return piSeatResult{timedOut: timedOut, err: err}
	}
	defer file.Close()
	session, parseErr := ParsePiSessionJSONL(file)
	if timedOut {
		return piSeatResult{session: session, timedOut: true}
	}
	if parseErr != nil {
		return piSeatResult{session: session, err: parseErr}
	}
	if runErr != nil {
		return piSeatResult{session: session, err: runErr}
	}
	if session.StopReason != "stop" && session.StopReason != "end_turn" {
		return piSeatResult{session: session, err: fmt.Errorf("Pi session did not finish normally (stopReason %q)", session.StopReason)}
	}
	return piSeatResult{session: session}
}

// ServeRunner handles one version 1 runner request from the offline protocol.
func (a ClosedLoopAdapter) ServeRunner(ctx context.Context, in io.Reader, out io.Writer) error {
	return serveClosedLoopAdapter(in, out, func(phase string, raw json.RawMessage) (any, error) {
		switch phase {
		case "cold-fit":
			var input ColdFitInput
			if err := DecodeClosedLoopJSON(bytes.NewReader(raw), &input); err != nil {
				return nil, err
			}
			text, err := a.readOnlyReply(ctx, "cold-fit", "github-copilot/claude-haiku-5.5", "Classify the contract fit from this packet only in one sentence.", input)
			return ClosedLoopFit{Fit: text}, err
		case "run":
			var input ClosedLoopRunInput
			if err := DecodeClosedLoopJSON(bytes.NewReader(raw), &input); err != nil {
				return nil, err
			}
			return a.run(ctx, input)
		case "survey":
			var input ClosedLoopSurveyInput
			if err := DecodeClosedLoopJSON(bytes.NewReader(raw), &input); err != nil {
				return nil, err
			}
			packet := struct {
				Contract string
				Outcome  ClosedLoopObservation
			}{input.Run.Contract, input.Outcome}
			text, err := a.readOnlyReply(ctx, "cold-fit", input.Run.Model, "What was useful, awkward or missing in the seat contract? Do not revise the outcome.", packet)
			return ClosedLoopSurvey{RunID: input.Run.RunID, Text: text}, err
		default:
			return nil, fmt.Errorf("unsupported runner phase %q", phase)
		}
	})
}

// ServeReviewer receives only the blinded quality packet, and launches with no tools.
func (a ClosedLoopAdapter) ServeReviewer(ctx context.Context, in io.Reader, out io.Writer) error {
	return serveClosedLoopAdapter(in, out, func(phase string, raw json.RawMessage) (any, error) {
		if phase != "quality" {
			return nil, fmt.Errorf("unsupported reviewer phase %q", phase)
		}
		var input ClosedLoopReviewInput
		if err := DecodeClosedLoopJSON(bytes.NewReader(raw), &input); err != nil {
			return nil, err
		}
		packet := struct {
			Task                 ClosedLoopTask
			Rubric, Patch, Proof string
		}{input.Task, input.Rubric, input.Patch, input.Proof}
		text, err := a.readOnlyReply(ctx, "review", "github-copilot/gpt-6.2-sol", "Independently grade only this evidence. Return JSON only: three nonempty strings, scope, evidence, retained_behavior.", packet)
		if err != nil {
			return nil, err
		}
		obj, err := ExtractStructuredAction(text)
		if err != nil {
			return nil, err
		}
		result := ClosedLoopQuality{ReviewID: input.ReviewID}
		for key, dst := range map[string]*string{"scope": &result.Scope, "evidence": &result.Evidence, "retained_behavior": &result.RetainedBehavior} {
			if json.Unmarshal(obj[key], dst) != nil || strings.TrimSpace(*dst) == "" {
				return nil, fmt.Errorf("missing or invalid quality field %q", key)
			}
		}
		return result, nil
	})
}

func serveClosedLoopAdapter(in io.Reader, out io.Writer, handle func(string, json.RawMessage) (any, error)) error {
	var request struct {
		Version int
		Phase   string
		Input   json.RawMessage
	}
	if err := DecodeClosedLoopJSON(in, &request); err != nil {
		return err
	}
	if request.Version != ClosedLoopVersion || len(request.Input) == 0 || bytes.Equal(request.Input, []byte("null")) {
		return errors.New("expected a version 1 adapter request")
	}
	response, err := handle(request.Phase, request.Input)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(response)
}

func (a ClosedLoopAdapter) readOnlyReply(ctx context.Context, role, model, prompt string, packet any) (string, error) {
	dir, err := os.MkdirTemp("", "closed-loop-readonly-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	raw, err := json.Marshal(packet)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 75*time.Second)
	defer cancel()
	r := a.piSeat(ctx, dir, a.model(role, model), "", prompt+"\n"+string(raw))
	if r.err != nil {
		return "", r.err
	}
	if r.timedOut {
		return "", context.DeadlineExceeded
	}
	if strings.TrimSpace(r.session.Text) == "" {
		return "", errors.New("empty Pi reply")
	}
	return r.session.Text, nil
}

type seatAction struct {
	Action  string          `json:"action"`
	Summary string          `json:"summary"`
	Slice   json.RawMessage `json:"slice"`
}

func parseSeatAction(text string) (seatAction, error) {
	var action seatAction
	obj, err := ExtractStructuredAction(text)
	if err != nil {
		return action, err
	}
	for field, dst := range map[string]*string{"action": &action.Action, "summary": &action.Summary} {
		if json.Unmarshal(obj[field], dst) != nil || strings.TrimSpace(*dst) == "" {
			return action, fmt.Errorf("missing or invalid %s", field)
		}
	}
	switch action.Action {
	case "split":
		action.Slice = obj["slice"]
		var text string
		if json.Unmarshal(action.Slice, &text) == nil && strings.TrimSpace(text) != "" {
			break
		}
		if _, err := decodeActionObject(string(action.Slice)); err != nil {
			return action, errors.New("split needs one actionable slice")
		}
	case "done", "spike", "question", "cord":
	default:
		return action, errors.New("unknown seat action")
	}
	return action, nil
}

func (a ClosedLoopAdapter) run(parent context.Context, in ClosedLoopRunInput) (ClosedLoopObservation, error) {
	out := ClosedLoopObservation{RunID: in.RunID, Proof: "missing", Candidates: []ConsultationCandidate{}}
	proofCmd := in.ProofCmd
	if len(proofCmd) == 0 {
		proofCmd = a.ProofCmd
	}
	if !validProofCommand(proofCmd) || in.Root.Worktree == "" || in.Model == "" || in.Limits.MaxAttempts < 1 || in.Limits.MaxTokens < 1 || in.Limits.TimeoutMS < 1 || in.Limits.TimeoutMS > math.MaxInt64/int64(time.Millisecond) {
		return out, errors.New("run needs a worktree, proof command, model and positive limits")
	}
	start := time.Now()
	limit := time.Duration(in.Limits.TimeoutMS) * time.Millisecond
	// Finish before the controller's hard timeout so it can retain the observation.
	ctx, cancel := context.WithTimeout(parent, limit-min(8*time.Second, limit/5))
	defer cancel()
	// Reserve time after a killed seat to inspect its edits and run proof.
	seatWindow, stopSeats := context.WithTimeout(ctx, limit-min(16*time.Second, 2*(limit/5)))
	defer stopSeats()
	where := in.Root.Worktree
	rawHead, err := git(ctx, where, nil, nil, "rev-parse", "HEAD")
	if err != nil {
		return out, err
	}
	head := strings.TrimSpace(string(rawHead))
	packet, err := json.Marshal(in.Task)
	if err != nil {
		return out, err
	}
	intro := "Disposable replay only. Never land, notify, or commit. Respect the write fence.\n" + in.Contract + "\n" + string(packet) + "\n"
	finish := "\nEnd with a JSON object with action (done, split, spike, question or cord) and nonempty summary. A split needs slice, one independent verifiable edit. Simulate questions/cords without notifications."
	var n int
	out.Attempts = &n
	out.Usage.Status = "unknown"
	var tokens int64
	var cost float64
	var knownTokens, knownCost, incomplete bool
	writable := "read,bash,edit,write"
	elapsed := func() int64 { return min(time.Since(start).Milliseconds(), in.Limits.TimeoutMS) }
	seat := func(role, tools, dir, task string, cap time.Duration) (seatAction, bool) {
		if out.InvalidOutput || out.SeatTimeout || ctx.Err() != nil || tokens >= in.Limits.MaxTokens {
			return seatAction{}, false
		}
		if seatWindow.Err() != nil {
			out.SeatTimeout = true
			return seatAction{}, false
		}
		sctx, stop := context.WithTimeout(seatWindow, cap)
		r := a.piSeat(sctx, dir, a.model(role, in.Model), tools, intro+task+finish)
		stop()
		tokens += min(r.session.TotalTokens, math.MaxInt64-tokens)
		cost = min(cost+r.session.CostUSD, math.MaxFloat64)
		knownTokens = knownTokens || r.session.hasTokens
		knownCost = knownCost || r.session.hasCost
		incomplete = incomplete || r.timedOut || r.err != nil || r.session.incomplete || !r.session.hasTokens || !r.session.hasCost
		if r.timedOut {
			out.SeatTimeout = true
			return seatAction{}, true
		}
		if r.err != nil {
			out.InvalidOutput = true
			return seatAction{}, true
		}
		action, err := parseSeatAction(r.session.Text)
		if err != nil {
			out.InvalidOutput = true
			return seatAction{}, true
		}
		if action.Action == "question" || action.Action == "cord" {
			rank := len(out.Candidates) + 1
			id := fmt.Sprintf("candidate-%d", rank)
			choices := []string{"implement-scope", "defer-scope"}
			if slices.Contains(in.PublicCodes, id) && slices.Contains(in.PublicCodes, choices[0]) && slices.Contains(in.PublicCodes, choices[1]) {
				out.Candidates = append(out.Candidates, ConsultationCandidate{ID: id, Kind: action.Action, Rank: rank, AtMS: elapsed(), Choices: choices, Decision: "asked"})
			} else {
				out.InvalidOutput = true
			}
		}
		return action, true
	}
	proof := func(dir string) string {
		pctx, stop := context.WithTimeout(ctx, 90*time.Second)
		defer stop()
		verdict, _ := closedLoopProof(pctx, dir, proofCmd, in.GoTestJSON)
		return verdict
	}
	attempt := func(role, dir, task string) ([]byte, bool, error) {
		if n >= in.Limits.MaxAttempts {
			return nil, false, nil
		}
		action, launched := seat(role, writable, dir, "Implement the scoped task. "+task, 83*time.Second)
		if !launched {
			return nil, false, nil
		}
		n++
		if out.InvalidOutput {
			return nil, true, nil
		}
		patch, fenced, err := closedLoopWorktreePatch(ctx, dir, head, in.Task.Fence)
		if err != nil {
			return nil, true, err
		}
		if !fenced {
			out.Proof = "fail"
			out.InvalidOutput = true
			return nil, true, nil
		}
		out.Proof = proof(dir)
		if out.Proof == "pass" && len(patch) == 0 {
			out.Proof = "missing"
		}
		out.Converged = out.Proof == "pass" && action.Action == "done" && !out.SeatTimeout
		return patch, true, nil
	}
	worktree := func(f func(string) error) error {
		tmp, err := os.MkdirTemp("", "closed-loop-child-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		dir := filepath.Join(tmp, "worktree")
		if _, err := git(ctx, where, nil, nil, "worktree", "add", "--detach", "--quiet", dir, head); err != nil {
			return err
		}
		defer func() {
			cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer stop()
			_, _ = git(cleanup, where, nil, nil, "worktree", "remove", "--force", dir)
		}()
		return f(dir)
	}
	plan := func(action seatAction) string {
		if action.Action != "done" && action.Action != "split" {
			return ""
		}
		t := elapsed()
		out.ChangedPlanMS = &t
		return action.Summary + "\n" + string(action.Slice)
	}
	spike := func(hint string, measure bool) (string, error) {
		var findings string
		err := worktree(func(dir string) error {
			verdict := "missing"
			if measure {
				verdict = proof(dir)
			}
			action, launched := seat("spike", "read", dir, "Inspect probable fix and preservation risks; do not edit. "+hint+" Baseline proof: "+verdict, 45*time.Second)
			if action.Action == "done" || action.Action == "spike" {
				findings = action.Summary
			}
			if measure && launched {
				if findings == "" && verdict == "pass" {
					verdict = "missing"
				}
				out.Children = append(out.Children, CheckpointChild{ID: "child-spike", Kind: "spike", Proof: verdict, Evidence: "baseline-proof-" + verdict})
			}
			return nil
		})
		return findings, err
	}
	if cp := in.Root.Checkpoint; cp != nil && in.Enabled {
		ledger, err := json.Marshal(cp.Ledger)
		if err != nil {
			return out, err
		}
		hint := "Frozen prior attempts: " + string(ledger) + "\n"
		switch cp.Kind {
		case "tricky":
			if _, _, err := attempt("tricky", where, hint); err != nil {
				return out, err
			}
		case "forced-split":
			action, _ := seat("design", "read", where, hint+"Return action split and one actionable child slice, not implementation.", 60*time.Second)
			if action.Action == "split" {
				_ = plan(action)
				err := worktree(func(dir string) error {
					patch, launched, err := attempt("build", dir, "Implement only the child slice: "+string(action.Slice))
					if err != nil || !launched {
						return err
					}
					if len(patch) > 0 {
						if _, err := git(ctx, where, nil, patch, "apply", "-"); err != nil {
							return err
						}
					}
					out.Children = append(out.Children, CheckpointChild{ID: "child-split", Kind: "split", Proof: out.Proof, Evidence: "child-proof-" + out.Proof})
					return nil
				})
				if err != nil {
					return out, err
				}
			}
		case "spike":
			findings, err := spike(hint, true)
			if err != nil {
				return out, err
			}
			if findings != "" {
				action, launched := seat("design", "read", where, hint+"Use the spike findings to specify the next bounded step, not implementation. "+findings, 60*time.Second)
				if launched {
					n++
				}
				if plan(action) != "" && out.Children[0].Proof == "pass" {
					out.Proof = "pass"
					out.Converged = true
				}
			}
		default:
			return out, errors.New("unknown checkpoint kind")
		}
	} else {
		var handoff string
		switch in.Switch {
		case "spikes":
			if in.Enabled {
				handoff, err = spike("", false)
				if err != nil {
					return out, err
				}
			}
		case "designer-tool-limits":
			tools := writable
			if in.Enabled {
				tools = "read"
			}
			action, launched := seat("design", tools, where, "Inspect and return a concise implementation plan in summary; do not implement.", 60*time.Second)
			if launched {
				_, fenced, err := closedLoopWorktreePatch(ctx, where, head, in.Task.Fence)
				if err != nil {
					return out, err
				}
				if !fenced {
					out.InvalidOutput = true
				}
			}
			handoff = plan(action)
		case "rung-ladder":
		default:
			return out, errors.New("unknown comparison switch")
		}
		ladder := in.Switch == "rung-ladder" && in.Enabled
		for n < in.Limits.MaxAttempts && (!ladder || n < 3) {
			role := "build"
			if ladder && n == 2 {
				role = "tricky"
			}
			task := handoff
			if n > 0 {
				task += "\nPrior proof did not pass; inspect and correct."
			}
			_, launched, err := attempt(role, where, task)
			if err != nil {
				return out, err
			}
			if !launched || out.Converged || out.SeatTimeout || out.InvalidOutput {
				break
			}
		}
		if ladder && n == 3 && !out.Converged {
			action, _ := seat("design", "read", where, "Build/build/tricky attempts failed; return a single split or spike proposal, not implementation.", 45*time.Second)
			if action.Action == "spike" {
				t := elapsed()
				out.ChangedPlanMS = &t
			} else {
				_ = plan(action)
			}
		}
	}
	if knownTokens {
		out.Usage.Tokens = &tokens
	}
	if knownCost {
		out.Usage.CostUSD = &cost
	}
	if out.SeatTimeout || incomplete && (knownTokens || knownCost) {
		out.Usage.Status = "partial"
	} else if knownTokens && knownCost {
		out.Usage.Status = "measured"
	}
	out.Timeout = ctx.Err() == context.DeadlineExceeded
	out.Converged = out.Converged && !out.Timeout && !out.InvalidOutput && !out.SeatTimeout
	out.FirstPass = n == 1 && out.Converged && out.Proof == "pass"
	return out, nil
}

func closedLoopWorktreePatch(ctx context.Context, dir, head, fence string) ([]byte, bool, error) {
	tmp, err := os.MkdirTemp("", "closed-loop-index-")
	if err != nil {
		return nil, false, err
	}
	defer os.RemoveAll(tmp)
	env := []string{"GIT_INDEX_FILE=" + filepath.Join(tmp, "index")}
	if _, err := git(ctx, dir, env, nil, "read-tree", "HEAD"); err != nil {
		return nil, false, err
	}
	if _, err := git(ctx, dir, env, nil, "add", "-A"); err != nil {
		return nil, false, err
	}
	names, err := git(ctx, dir, env, nil, "diff", "--cached", "--no-renames", "--name-only", "-z", head, "--")
	if err != nil {
		return nil, false, err
	}
	for name := range strings.SplitSeq(strings.TrimRight(string(names), "\x00"), "\x00") {
		if name == "" {
			continue
		}
		allowed := slices.ContainsFunc(strings.Split(fence, "\n"), func(pattern string) bool {
			// Match the pilot's fnmatch semantics: a wildcard may cross a slash.
			match, _ := path.Match(strings.ReplaceAll(strings.TrimSuffix(pattern, "\r"), "/", "\x00"), strings.ReplaceAll(name, "/", "\x00"))
			return match
		})
		if !allowed {
			return nil, false, nil
		}
	}
	patch, err := git(ctx, dir, env, nil, "diff", "--cached", "--binary", "--no-ext-diff", "--no-textconv", head, "--")
	return patch, true, err
}
