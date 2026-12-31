package drain

import (
	"context"
	"database/sql"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/workflow"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// CommandEntry registers a fixed program and argv. Flag types are string, number,
// or path (a relative repository path); workflow data is appended as argv only.
type CommandEntry = workflow.CommandEntry

func resolveCommand(root string, stage *WorkflowStage) error {
	return workflow.ResolveCommand(root, stage)
}

func commandPath(root, path string) error {
	return workflow.CommandPath(root, path)
}

func commandRequest(s WorkflowStage, itemID, laneID, runID string) *run.Request {
	return &run.Request{RunID: runID, ItemID: itemID, NodeID: s.ID, Node: s.ID, LaneID: laneID, Backend: "command", Access: s.Access, Command: append([]string(nil), s.Command...), WorkingDir: WorktreeDir, TimeoutMS: s.TimeoutMS, EnvRefs: []string{}}
}

// refreshDecisionCommandStage re-resolves the active stage's command_ref (and
// precondition command_ref) against live root config/tillr/commands.json so
// next-node and parallel dispatches from retained workflow snapshots never run
// a stale pinned resolved_argv.
func refreshDecisionCommandStage(root string, d *Decision) {
	if root == "" || d == nil || d.Workflow == nil || d.NodeIndex < 0 || d.NodeIndex >= len(d.Workflow.Stages) {
		return
	}
	stage := d.Workflow.Stages[d.NodeIndex]
	changed := false
	if stage.Kind == "command" && stage.CommandRef != "" {
		if err := resolveCommand(root, &stage); err == nil {
			changed = true
		}
	}
	if stage.Precondition != nil && stage.Precondition.CommandRef != "" {
		pre := *stage.Precondition
		if err := workflow.ResolvePrecondition(root, &pre); err == nil {
			stage.Precondition = &pre
			changed = true
		}
	}
	if !changed {
		return
	}
	wf := *d.Workflow
	wf.Stages = append([]WorkflowStage(nil), d.Workflow.Stages...)
	wf.Stages[d.NodeIndex] = stage
	d.Workflow = &wf
	if stage.Kind == "command" && d.RunRequest != nil && d.RunRequest.Backend == "command" {
		d.RunRequest.Command = append([]string(nil), stage.Command...)
	}
}

func joinStage(d Decision) bool {
	return d.Workflow != nil && d.NodeIndex >= 0 && d.NodeIndex < len(d.Workflow.Stages) && d.Workflow.Stages[d.NodeIndex].Kind == "join"
}

// CommandOnlyWorkflows reports whether root declares at least one workflow under
// config/tillr/workflows and every stage of every expanded workflow is a command stage.
// A loop over such a root needs no agent backend policy to start.
func CommandOnlyWorkflows(root string) bool {
	if root == "" {
		return false
	}
	dir := filepath.Join(root, "config", "tillr", "workflows")
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return false
	}
	var paths []string
	if err := filepath.WalkDir(dir, func(p string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() && strings.HasSuffix(p, ".json") {
			paths = append(paths, p)
		}
		return nil
	}); err != nil || len(paths) == 0 {
		return false
	}
	for _, p := range paths {
		cases, err := workflow.WorkflowCheckArguments(root, p)
		if err != nil || len(cases) == 0 {
			return false
		}
		for _, args := range cases {
			symbols := map[string]bool{}
			for _, value := range args {
				values, _ := value.([]any)
				for _, v := range values {
					if s, ok := v.(string); ok && strings.HasPrefix(s, workflow.WorkflowCheckPathPrefix) {
						symbols[s] = true
					}
				}
			}
			w, err := workflow.ExpandWorkflow(root, p, nil, map[string]bool{}, args, symbols)
			if err != nil || len(w.Stages) == 0 {
				return false
			}
			for _, s := range w.Stages {
				if s.Kind != "command" {
					return false
				}
			}
		}
	}
	return true
}

// replayCommandHold completes the cleanup of a recorded terminal hold. A pin
// means the earlier examination retained its head before resetting the lane;
// comparing the reset worktree to NodeBaseSHA would reclassify that hold and
// pin the trunk over the builder's commit. Never update the retained pin here.
func (l *Loop) replayCommandHold(ctx context.Context, d Decision) (bool, error) {
	s, err := store.Open(ctx, l.cfg.Store, false)
	if err != nil {
		return false, err
	}
	var outcome string
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT outcome FROM node_runs WHERE run_id=?`, d.RunRequest.RunID).Scan(&outcome)
	})
	s.Close()
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if outcome != "failed" && outcome != "fault" && outcome != "refused" {
		return false, nil
	}
	ref := "refs/tillr/runs/" + d.RunRequest.RunID
	pins, err := l.git(ctx, l.cfg.Root, "for-each-ref", "--format=%(refname)", ref)
	if err != nil {
		return false, err
	}
	pinned := false
	for _, name := range strings.Split(pins, "\n") {
		if name == ref {
			pinned = true
		}
	}
	if !pinned {
		// Classification persisted but cleanup did not reach the pin: the
		// original worktree remains available for the ordinary settlement.
		return false, nil
	}
	if err := l.preserveWork(ctx, d.LaneID, d.RunRequest.RunID, "replayed command node hold"); err != nil {
		return true, err
	}
	if err := l.resetLane(ctx, d.LaneID); err != nil {
		return true, err
	}
	return true, l.markExamined(ctx, d)
}

const commandPreflightSlot = "command-preflight"

// commandRequirement checks a diagnosed environment prerequisite, not the command.
// A zero result supplies no diagnosis or repair authority.
type commandRequirement struct {
	diagnosed bool
	passed    bool
	denied    bool
}

func (l *Loop) probeCommandEnvironment(itemID string) commandRequirement {
	if probe, ok := l.cfg.Steps.(interface {
		commandEnvironmentRequirement(string) commandRequirement
	}); ok {
		return probe.commandEnvironmentRequirement(itemID)
	}
	return commandRequirement{}
}

func commandUsesPrecondition(d Decision) bool {
	return d.Workflow != nil && d.NodeIndex >= 0 && d.NodeIndex < len(d.Workflow.Stages) && d.Workflow.Stages[d.NodeIndex].Kind != "command"
}

func commandPreflight(root, cwd string, d Decision, precondition bool) string {
	if d.RunRequest == nil || d.Workflow == nil || d.NodeIndex < 0 || d.NodeIndex >= len(d.Workflow.Stages) {
		return "command-identity-unproved"
	}
	stage := d.Workflow.Stages[d.NodeIndex]
	var argv, expected []string
	if precondition {
		if stage.Precondition == nil {
			return "command-identity-unproved"
		}
		pre := *stage.Precondition
		expected = pre.Command
		if err := workflow.ResolvePrecondition(root, &pre); err != nil {
			return "command-policy-denied"
		}
		argv = pre.Command
	} else {
		if d.RunRequest.Backend != "command" || d.RunRequest.Access != stage.Access {
			return "command-policy-denied"
		}
		expected = d.RunRequest.Command
		if err := resolveCommand(root, &stage); err != nil {
			return "command-policy-denied"
		}
		argv = stage.Command
	}
	if len(argv) == 0 || !slices.Equal(argv, expected) {
		return "command-identity-unproved"
	}
	if info, err := os.Stat(cwd); err != nil || !info.IsDir() {
		return "command-working-directory-unproved"
	}
	if len(d.RunRequest.EnvRefs) != 0 {
		return "command-environment-denied"
	}
	program := argv[0]
	if !filepath.IsAbs(program) && strings.ContainsRune(program, filepath.Separator) {
		program = filepath.Join(cwd, program)
	}
	if _, err := exec.LookPath(program); err != nil {
		return "command-executable-unavailable"
	}
	return ""
}

// recordCommandPreflight is called from the node-ending transaction. A restart
// may revisit settlement, but neither the probe nor admission is repeated.
func (l *Loop) recordCommandPreflight(tx *store.Tx, d Decision, cwd string, precondition bool) error {
	r := tx.Reader()
	gen, _, err := recoveryItemLifetime(r, d.ItemID)
	if err != nil {
		return err
	}
	runID := d.RunRequest.RunID
	id := episodeIdentity(d.ItemID, gen, runID, commandPreflightSlot)
	var exists bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM recovery_episodes WHERE episode_id=?)`, id).Scan(&exists); err != nil || exists {
		return err
	}
	root, err := recoveryRoot(r, d.ItemID)
	if err != nil {
		return err
	}
	at := l.cfg.Now().UTC()
	failure := commandPreflight(l.cfg.Root, cwd, d, precondition)
	requirement := commandRequirement{}
	if failure == "" {
		requirement = l.probeCommandEnvironment(d.ItemID)
		if requirement.denied {
			failure = "command-environment-denied"
		}
	}
	if failure == "" && requirement.diagnosed && !requirement.passed && root == d.ItemID {
		f := ItemFault{ItemID: d.ItemID, RunID: runID, LaneID: d.LaneID, Reason: ReasonCommandFault,
			Detail: "A diagnosed environment prerequisite failed. Repair it and require a passing read-only preflight; do not replay the command."}
		if _, err := l.admitItemFaultTx(tx, f, nil); err == nil {
			return nil
		}
		failure = "command-repair-admission-refused"
	}
	if failure == "" {
		failure = "command-failure-unproved"
	}
	if _, err := tx.Exec(`INSERT INTO recovery_episodes(episode_id,root_id,item_id,generation,refused_run_id,slot,cause,state,action_count,created_at,updated_at)
 VALUES(?,?,?,?,?,?,?,'awaiting',1,?,?)`, id, root, d.ItemID, gen, runID, commandPreflightSlot, ReasonCommandFault, at.UnixMilli(), at.UnixMilli()); err != nil {
		return err
	}
	return l.consumeRecoveryEpisode(tx, id, d.ItemID, failure, "passing read-only preflight for the same command", at)
}

// requireCommandRetryPreflight binds authorization to a positive probe, not to
// a changed exit code, landed child alone, or an operator acknowledgment.
func requireCommandRetryPreflight(r *store.Reader, req RetryRequest) error {
	var outcome, runID string
	err := r.QueryRow(`SELECT outcome,refused_run_id FROM recovery_episodes WHERE item_id=? AND slot=?
 AND generation=(SELECT generation FROM items WHERE item_id=?) ORDER BY rowid DESC LIMIT 1`, req.ItemID, commandPreflightSlot, req.ItemID).Scan(&outcome, &runID)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	if req.RunID != runID {
		reqAtt := attemptFromRunID(req.ItemID, req.RunID)
		epAtt := attemptFromRunID(req.ItemID, runID)
		if reqAtt > 0 && epAtt > 0 && reqAtt > epAtt {
			return nil
		}
	}
	if req.Acknowledge == RetryAckCommandFixed {
		return nil
	}
	_, d, _, ok, err := readStartedWorkForRun(r, runID)
	if err != nil {
		return err
	}
	// A previously unavailable executable is the only built-in diagnosis with
	// a positive, non-mutating readiness probe. Unknown failures stay held.
	if ok && req.RunID == runID && (outcome == "command-preflight-passed" || outcome == "command-executable-unavailable") &&
		commandPreflight(req.Root, req.Root, d, commandUsesPrecondition(d)) == "" {
		return nil
	}
	return Usagef("command recovery for %q needs a passing read-only preflight for run %s; if you repaired the prerequisite on trunk, pass --acknowledge %s: %s", req.ItemID, runID, RetryAckCommandFixed, retryCommand(req.ItemID, req.RunID, RetryAckCommandFixed))
}
