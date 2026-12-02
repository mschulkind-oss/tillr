package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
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
// as a candidate judgment. Describe is the only call made to the hook program.
func (s *ProcessSteps) checkHooks(ctx context.Context) error {
	if s.hooks == nil {
		return nil
	}
	argv := append(append([]string{}, s.hooks.Argv...), "describe")
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = s.Root
	cmd.Env = withGitCeilingEnv(os.Environ(), s.LaneRoot)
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
		cmd := exec.CommandContext(ctx, s.ItemBin, "state", "--help")
		cmd.Dir = s.Root
		cmd.Env = withGitCeilingEnv(os.Environ(), s.LaneRoot)
		out, err := cmd.CombinedOutput()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return Usagef("configuration fault: item state --help: %v: %s", err, strings.TrimSpace(string(out)))
		}
		for _, flag := range []string{"--store", "--item", "--state", "--now", "--reason", "--by", "--resolves-via", "--require-verdicts"} {
			// Go's flag help uses a single dash; both spellings parse identically.
			if !strings.Contains(string(out), strings.TrimPrefix(flag, "-")) {
				return Usagef("configuration fault: item state does not accept %s", flag)
			}
		}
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
	env := withoutProcessEnv(os.Environ(), "TILLR_LANE_DIR", "TILLR_SCRATCH_DIR")
	env = append(env, "TILLR_LANE_DIR="+laneDir, "TILLR_SCRATCH_DIR="+scratchDir)
	cmd.Env = withGitCeilingEnv(env, laneRoot)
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
