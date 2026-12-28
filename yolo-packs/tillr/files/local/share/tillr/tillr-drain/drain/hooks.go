package drain

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/graphpolicy"
	"github.com/mschulkind-oss/tillr-drain/internal/graphwire"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/procgroup"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/subprocenv"
)

// Hook protocol: tools/tillr/definition/README.md, Hook program contract.
// These internal command keys preserve a definition's argv exactly; CLI programs
// continue to use their historical whitespace-separated command form.
const (
	hookCommandPrefix        = "definition-hook:"
	runReleasedKind          = "drain.run-released"
	defaultReleaseRunTimeout = 30 * time.Second
)

func init() {
	if err := event.Register(runReleasedKind, Utility); err != nil {
		panic(err)
	}
}

func hookFlags(name string) []string {
	candidate := []string{"--item", "--lane", "--run", "--worktree", "--base", "--head", "--root"}
	switch name {
	case "gate":
		return candidate
	case "land":
		return append(candidate, "--observed-trunk", "--base-ref", "--message-from")
	case "verdict":
		return append(candidate, "--store", "--verdict")
	case "fixer-gate":
		return append(candidate, "--only")
	case "replay":
		return []string{"--only"}
	case "rolling":
		return []string{"--all", "--since"}
	case "complete-item":
		return []string{"--item", "--run", "--store", "--root", "--artifact-dir"}
	case "after-completion":
		return []string{"--item", "--store", "--root"}
	case "detail":
		return []string{"--body-ref", "--root"}
	case "release-run":
		return []string{"--item", "--run", "--node", "--lane", "--end-cause", "--store", "--root"}
	default:
		return nil
	}
}

// ConfigureHooks selects definition defaults only for step flags not explicitly
// supplied (including an explicit empty flag). A nil declaration changes nothing.
func (s *ProcessSteps) ConfigureHooks(hooks *definition.Hooks, explicit map[string]bool) {
	s.hooks = hooks
	s.hookCommands = map[string][]string{}
	if hooks == nil {
		return
	}
	for _, step := range []struct {
		name    string
		program *string
		suffix  string
	}{
		{"gate", &s.GateProgram, ""}, {"land", &s.LandProgram, ""}, {"verdict", &s.VerdictProgram, ""},
		{"replay", &s.ReplayProgram, " --only {only}"}, {"rolling", &s.RollingProgram, " {since}"}, {"fixer-gate", &s.FixerGateProgram, ""},
	} {
		if explicit[step.name] {
			continue
		}
		*step.program = ""
		if !slices.Contains(hooks.Names, step.name) {
			continue
		}
		key := hookCommandPrefix + step.name
		s.hookCommands[key] = append(append([]string{}, hooks.Argv...), step.name)
		*step.program = key + step.suffix
	}
}

func (s *ProcessSteps) commandArgv(program string) []string {
	words := strings.Fields(program)
	if len(words) == 0 {
		return nil
	}
	if argv, ok := s.hookCommands[words[0]]; ok {
		return append(append([]string{}, argv...), words[1:]...)
	}
	return words
}

func (s *ProcessSteps) isHookCommand(program string) bool {
	words := strings.Fields(program)
	return len(words) > 0 && s.hookCommands[words[0]] != nil
}

// checkHooks runs outside all store transactions, as part of CheckPrograms, not
// as a candidate judgment. Foreign graph-policy fixtures run after describe.
func (s *ProcessSteps) checkHooks(ctx context.Context) error {
	if s.hooks == nil {
		return nil
	}
	argv := append(append([]string{}, s.hooks.Argv...), "describe")
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = s.Root
	childSpec(s.baseEnv(), s.LaneRoot).Apply(cmd)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return Usagef("configuration fault: hook describe %v failed: %v: %s", s.hooks.Argv, err, strings.TrimSpace(stderr.String()))
	}
	var description struct {
		Hooks map[string][]string `json:"hooks"`
	}
	decoder := json.NewDecoder(strings.NewReader(string(out)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&description); err != nil {
		return Usagef("configuration fault: hook describe: %v", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return Usagef("configuration fault: hook describe must print exactly one JSON object")
	}
	for _, name := range s.hooks.Names {
		accepted, ok := description.Hooks[name]
		if !ok {
			return Usagef("configuration fault: hook %q is listed by the definition but not answered by describe", name)
		}
		for _, flag := range hookFlags(name) {
			if !slices.Contains(accepted, flag) {
				return Usagef("configuration fault: hook %q does not accept %s", name, flag)
			}
		}
	}
	if slices.Contains(s.hooks.Names, "complete-item") {
		if s.ItemBin == "" {
			return Usagef("configuration fault: complete-item requires an item binary with --require-verdicts")
		}
		// The state face's flags are pinned by tillr-item/contract/faces/state.json and
		// tested there; the loop reads the contract, never the binary's help text.
	}
	if slices.Contains(s.hooks.Names, "graph-policy") {
		return s.checkGraphPolicyFixtures(ctx)
	}
	return nil
}

func (s *ProcessSteps) reportHookSource(report io.Writer, name, program string) {
	fmt.Fprintf(report, "loop: step %s: definition hook %v\n", name, s.commandArgv(program))
}

type releaseRunRequest struct {
	ItemID   string `json:"item_id"`
	RunID    string `json:"run_id"`
	NodeID   string `json:"node_id,omitempty"`
	LaneID   string `json:"lane_id,omitempty"`
	EndCause string `json:"end_cause,omitempty"`
}

type runReleaseFailedError struct {
	RunID  string
	Detail string
}

func (e *runReleaseFailedError) Error() string {
	return ReasonRunReleaseFailed + ": " + e.Detail
}

func isRunReleaseFailed(err error) bool {
	var target *runReleaseFailedError
	return errors.As(err, &target)
}

func (l *Loop) releaseRunDeclaredFastCheck() (known bool, declared bool) {
	if ps, ok := l.cfg.Steps.(*ProcessSteps); ok && ps.hooks != nil {
		return true, slices.Contains(ps.hooks.Names, "release-run")
	}
	return false, false
}

func (l *Loop) ensureRunReleased(ctx context.Context, req releaseRunRequest) error {
	if req.RunID == "" || l.cfg.Store == "" {
		return nil
	}
	if known, declared := l.releaseRunDeclaredFastCheck(); known && !declared {
		return nil
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	var hooks *definition.Hooks
	var alreadyReleased bool
	var alreadyFailed bool
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		declared, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		if declared.Parsed.Hooks == nil || !slices.Contains(declared.Parsed.Hooks.Names, "release-run") {
			return nil
		}
		hooks = declared.Parsed.Hooks
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE object_type='run' AND object_id=? AND kind=?)`, req.RunID, runReleasedKind).Scan(&alreadyReleased); err != nil {
			return err
		}
		if alreadyReleased {
			return nil
		}
		var dbItem, laneID, nodeID, endCause string
		scanErr := r.QueryRow(`SELECT COALESCE(item_id,''), COALESCE(lane_id,''), COALESCE(node,''), COALESCE(end_cause,'') FROM runs WHERE run_id = ?`, req.RunID).Scan(&dbItem, &laneID, &nodeID, &endCause)
		if scanErr != nil && !errors.Is(scanErr, sql.ErrNoRows) {
			return scanErr
		}
		if req.ItemID == "" {
			req.ItemID = dbItem
		}
		if req.LaneID == "" {
			req.LaneID = laneID
		}
		if req.NodeID == "" {
			req.NodeID = nodeID
		}
		if req.EndCause == "" {
			req.EndCause = endCause
		}
		if req.EndCause == "" {
			req.EndCause = run.EndLeaseReclaimed
		}
		if req.ItemID != "" {
			if faults, fErr := ReadItemFaults(r); fErr == nil {
				if f, ok := faults[req.ItemID]; ok && f.Reason == ReasonRunReleaseFailed && (f.RunID == "" || f.RunID == req.RunID) {
					alreadyFailed = true
				}
			}
		}
		return nil
	})
	s.Close()
	if err != nil || hooks == nil || alreadyReleased {
		return err
	}
	if alreadyFailed {
		return &runReleaseFailedError{RunID: req.RunID, Detail: "run-release-failed hold already active"}
	}
	if detail, err := invokeReleaseRunHook(ctx, l.cfg.Root, l.cfg.LaneRoot, l.cfg.Store, hooks, req); err != nil {
		if req.ItemID != "" {
			if holdErr := l.holdItemFault(ctx, Candidate{ItemID: req.ItemID, RunID: req.RunID, LaneID: req.LaneID}, ReasonRunReleaseFailed, detail); holdErr != nil && asItemTerminal(holdErr) == nil {
				return holdErr
			}
		}
		return &runReleaseFailedError{RunID: req.RunID, Detail: detail}
	}
	return recordRunReleased(ctx, l.cfg.Store, req, l.cfg.Now().UTC())
}

// ReleaseRunForRetry re-runs the charter's release-run hook for a held run
// outside any SQLite write transaction and records drain.run-released on exit 0.
func ReleaseRunForRetry(ctx context.Context, storePath, root, laneRoot, itemID, runID string, now time.Time) error {
	if storePath == "" || runID == "" {
		return nil
	}
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return err
	}
	var hooks *definition.Hooks
	var alreadyReleased bool
	req := releaseRunRequest{ItemID: itemID, RunID: runID}
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		declared, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		if declared.Parsed.Hooks == nil || !slices.Contains(declared.Parsed.Hooks.Names, "release-run") {
			return nil
		}
		hooks = declared.Parsed.Hooks
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE object_type='run' AND object_id=? AND kind=?)`, runID, runReleasedKind).Scan(&alreadyReleased); err != nil {
			return err
		}
		if alreadyReleased {
			return nil
		}
		var dbItem, laneID, nodeID, endCause string
		scanErr := r.QueryRow(`SELECT COALESCE(item_id,''), COALESCE(lane_id,''), COALESCE(node,''), COALESCE(end_cause,'') FROM runs WHERE run_id = ?`, runID).Scan(&dbItem, &laneID, &nodeID, &endCause)
		if scanErr != nil && !errors.Is(scanErr, sql.ErrNoRows) {
			return scanErr
		}
		if req.ItemID == "" {
			req.ItemID = dbItem
		}
		req.LaneID = laneID
		req.NodeID = nodeID
		req.EndCause = endCause
		if req.LaneID == "" && req.ItemID != "" {
			if faults, fErr := ReadItemFaults(r); fErr == nil {
				if f, ok := faults[req.ItemID]; ok && f.RunID == runID {
					req.LaneID = f.LaneID
				}
			}
		}
		if req.EndCause == "" {
			req.EndCause = run.EndLeaseReclaimed
		}
		return nil
	})
	s.Close()
	if err != nil || hooks == nil || alreadyReleased {
		return err
	}
	if detail, err := invokeReleaseRunHook(ctx, root, laneRoot, storePath, hooks, req); err != nil {
		return Usagef("release-run failed for run %q: %s", runID, detail)
	}
	return recordRunReleased(ctx, storePath, req, now)
}

func invokeReleaseRunHook(ctx context.Context, root, laneRoot, storePath string, hooks *definition.Hooks, req releaseRunRequest) (string, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return err.Error(), err
	}
	absStore, err := filepath.Abs(storePath)
	if err != nil {
		return err.Error(), err
	}
	var laneDir, scratchDir string
	if laneRoot != "" && req.LaneID != "" {
		laneDir, err = filepath.Abs(filepath.Join(laneRoot, req.LaneID))
		if err != nil {
			return err.Error(), err
		}
		scratchDir = run.ScratchDir(laneDir, req.RunID)
	}
	hookCtx, cancel := context.WithTimeout(ctx, defaultReleaseRunTimeout)
	defer cancel()
	argv := append(append([]string{}, hooks.Argv...), "release-run",
		"--item", req.ItemID,
		"--run", req.RunID,
		"--node", req.NodeID,
		"--lane", req.LaneID,
		"--end-cause", req.EndCause,
		"--store", absStore,
		"--root", absRoot,
	)
	cmd := exec.CommandContext(hookCtx, argv[0], argv[1:]...)
	cmd.Dir = absRoot
	env := subprocenv.Tool(nil).WithStrip("TILLR_LANE_DIR", "TILLR_SCRATCH_DIR").WithMergeRaw("TILLR_LANE_DIR="+laneDir, "TILLR_SCRATCH_DIR="+scratchDir).Build()
	childSpec(env, laneRoot).Apply(cmd)
	var stderr stderrTail
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		detail := fmt.Sprintf("release-run hook %s failed for run %s: %v", hooks.Argv[0], req.RunID, err)
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			detail = fmt.Sprintf("release-run hook %s exited %d for run %s", hooks.Argv[0], exit.ExitCode(), req.RunID)
		} else if hookCtx.Err() == context.DeadlineExceeded {
			detail = fmt.Sprintf("release-run hook %s timed out for run %s", hooks.Argv[0], req.RunID)
		}
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			detail += ": " + msg
		}
		return detail, err
	}
	return "", nil
}

func recordRunReleased(ctx context.Context, storePath string, req releaseRunRequest, at time.Time) error {
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		return err
	}
	defer s.Close()
	if at.IsZero() {
		at = time.Now().UTC()
	}
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		var exists bool
		if err := tx.Reader().QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE object_type='run' AND object_id=? AND kind=?)`, req.RunID, runReleasedKind).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return nil
		}
		return appendEffect(tx, runReleasedKind, req.RunID, req, at.UTC())
	})
}

// Lifecycle hook event names passed in TILLR_HOOK_EVENT for [hooks] in .tillr.toml.
const (
	LifecycleHookLand    = "land"
	LifecycleHookClose   = "close"
	LifecycleHookBlocked = "blocked"
)

// runLifecycleHooks executes any configured [hooks] commands for eventName
// ("land", "close", or "blocked") via `sh -c` with a bounded per-command timeout.
// Failures and timeouts are logged as warnings and never revert or fail the transition.
func (l *Loop) runLifecycleHooks(ctx context.Context, eventName, itemID, itemState, commitSHA string) {
	if l == nil || itemID == "" {
		return
	}
	hooksCfg := l.postLandingSettings().Hooks
	var commands []string
	switch eventName {
	case LifecycleHookLand:
		commands = hooksCfg.OnLand
	case LifecycleHookClose:
		commands = hooksCfg.OnClose
	case LifecycleHookBlocked:
		commands = hooksCfg.OnBlocked
	default:
		return
	}
	if len(commands) == 0 {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	itemTitle, storeState := l.lookupItemHookMeta(ctx, itemID)
	if itemState == "" {
		itemState = storeState
	}
	timeout := hooksCfg.Timeout()
	rootDir := l.cfg.Root
	storePath := l.cfg.Store

	baseSpec := subprocenv.Tool(nil).WithStrip(
		"TILLR_HOOK_EVENT",
		"TILLR_ITEM_ID",
		"TILLR_ITEM_TITLE",
		"TILLR_ITEM_STATE",
		"TILLR_COMMIT_SHA",
		"TILLR_STORE_PATH",
		"TILLR_ROOT",
	).WithMergeRaw(
		"TILLR_HOOK_EVENT="+eventName,
		"TILLR_ITEM_ID="+itemID,
		"TILLR_ITEM_TITLE="+itemTitle,
		"TILLR_ITEM_STATE="+itemState,
		"TILLR_COMMIT_SHA="+commitSHA,
		"TILLR_STORE_PATH="+storePath,
		"TILLR_ROOT="+rootDir,
	)

	for i, command := range commands {
		if strings.TrimSpace(command) == "" {
			continue
		}
		hookCtx, cancel := context.WithTimeout(ctx, timeout)
		cmd := exec.CommandContext(hookCtx, "sh", "-c", command)
		if rootDir != "" {
			cmd.Dir = rootDir
		}
		baseSpec.Apply(cmd)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error {
			if cmd.Process != nil {
				_ = procgroup.Kill(cmd.Process.Pid)
			}
			return nil
		}
		cmd.WaitDelay = 200 * time.Millisecond
		out, err := cmd.CombinedOutput()
		timedOut := errors.Is(hookCtx.Err(), context.DeadlineExceeded)
		cancel()
		if err != nil {
			detail := strings.TrimSpace(string(out))
			if len(detail) > 500 {
				detail = detail[:500] + "..."
			}
			if timedOut {
				l.reportf("loop: warning: lifecycle hook %s[%d] for %s timed out after %s: %v (output: %q)\n",
					eventName, i, itemID, timeout, err, detail)
			} else {
				l.reportf("loop: warning: lifecycle hook %s[%d] for %s failed: %v (output: %q)\n",
					eventName, i, itemID, err, detail)
			}
		}
	}
}

func (l *Loop) lookupItemHookMeta(ctx context.Context, itemID string) (title, state string) {
	if l.cfg.Store == "" || itemID == "" {
		return "", ""
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return "", ""
	}
	defer s.Close()
	_ = s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COALESCE(title, ''), COALESCE(state, '') FROM items WHERE item_id = ?`, itemID).Scan(&title, &state)
	})
	return title, state
}

func (s *ProcessSteps) checkGraphPolicyFixtures(ctx context.Context) error {
	if len(s.GraphPolicyFixtures) == 0 {
		return Usagef("graph-policy: graph_policy_fixtures must be nonempty")
	}
	names := map[string]bool{}
	for _, fixture := range s.GraphPolicyFixtures {
		fault := func(err error) error { return Usagef("graph-policy fixture %q: %v", fixture.Name, err) }
		if strings.TrimSpace(fixture.Name) == "" || names[fixture.Name] {
			return Usagef("graph-policy fixture %q: name must be nonblank and unique", fixture.Name)
		}
		names[fixture.Name] = true
		input, err := graphpolicy.DecodeForeignRequest(fixture.Input)
		if err != nil {
			return fault(err)
		}
		if _, err := graphpolicy.DecodeForeignResponse(fixture.Want); err != nil {
			return fault(err)
		}
		var answers [2][]byte
		for i := range answers {
			argv := append(append([]string{}, s.hooks.Argv...), "graph-policy")
			cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
			cmd.Dir = s.Root
			childSpec(s.baseEnv(), s.LaneRoot).Apply(cmd)
			cmd.Stdin = bytes.NewReader(fixture.Input)
			var stderr strings.Builder
			cmd.Stderr = &stderr
			answers[i], err = cmd.Output()
			if err != nil {
				return Usagef("graph-policy fixture %q: invocation %d failed: %v: %s", fixture.Name, i+1, err, strings.TrimSpace(stderr.String()))
			}
			response, err := graphpolicy.DecodeForeignResponse(answers[i])
			if err != nil {
				return fault(err)
			}
			if refusal := graphwire.CheckForeign(input.Graph, response.Transformation.Request()); refusal != nil {
				return Usagef("graph-policy fixture %q: store refusal: %v", fixture.Name, refusal)
			}
		}
		if !foreignJSONEqual(answers[0], answers[1]) {
			return Usagef("graph-policy fixture %q: unequal answers from two fresh processes (nondeterministic)", fixture.Name)
		}
		if !foreignJSONEqual(answers[0], fixture.Want) {
			return Usagef("graph-policy fixture %q: answer differs from want", fixture.Name)
		}
	}
	return nil
}

// foreignJSONEqual compares two answers as decoded typed responses. Object key order
// and whitespace vanish in the decode; array order stays significant; an omitted optional
// field equals its zero value because the typed encoding omits exactly those fields.
func foreignJSONEqual(a, b []byte) bool {
	ra, err := graphpolicy.DecodeForeignResponse(a)
	if err != nil {
		return false
	}
	rb, err := graphpolicy.DecodeForeignResponse(b)
	if err != nil {
		return false
	}
	ja, err := json.Marshal(ra)
	if err != nil {
		return false
	}
	jb, err := json.Marshal(rb)
	return err == nil && bytes.Equal(ja, jb)
}

// GraphPolicyInvoke runs the definition's graph-policy hook for one item graph. It is
// nil unless the definition declares the hook, so the native policy stays the default.
func (s *ProcessSteps) GraphPolicyInvoke() func(context.Context, []byte) ([]byte, error) {
	if s == nil || s.hooks == nil || !slices.Contains(s.hooks.Names, "graph-policy") {
		return nil
	}
	return func(ctx context.Context, stdin []byte) ([]byte, error) {
		argv := append(append([]string{}, s.hooks.Argv...), "graph-policy")
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		cmd.Dir = s.Root
		childSpec(s.baseEnv(), s.LaneRoot).Apply(cmd)
		cmd.Stdin = bytes.NewReader(stdin)
		out, err := cmd.Output()
		var exit *exec.ExitError
		if errors.As(err, &exit) && len(bytes.TrimSpace(exit.Stderr)) > 0 {
			return out, fmt.Errorf("%w: %s", err, bytes.TrimSpace(exit.Stderr))
		}
		return out, err
	}
}
