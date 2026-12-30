// Package heavy is the read-only proof-ref and run-report contract shared by drain and view.
package heavy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/disabledtests"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/mschulkind-oss/tillr/procgroup"
	"time"
)

// GreenRef is the single proof pointer. No rolling_state row is consulted.
const (
	GreenRef        = "refs/tillr/green"
	RunningLockFile = "heavy-running.lock"
	RunningFile     = "heavy-running.json"
	gitCancelGrace  = 30 * time.Second
)

var classifyCheck = checkresult.Classify

// HeavyCheck carries a check's verdict and attribution, not just the program's exit.
// A budget is a reported target; only a failing verdict or repeated stall is red.
// DisabledTest is one test the trunk proof disabled because it failed: the go-test
// selector that goes on the tracked disabled list and the first line of its own output.
type DisabledTest struct {
	Selector  string `json:"selector"`
	FirstLine string `json:"first_line,omitempty"`
	// Output is the head of the test's own output slice, cut to the mechanic job's bounds
	// so a mass failure cannot bloat the published run.
	Output string `json:"output,omitempty"`
}

type HeavyCheck struct {
	// CarriedRedFrom is the judged tip of an unresolved check not proved by this receipt.
	CarriedRedFrom string `json:"carried_red_from,omitempty"`
	CheckID        string `json:"check_id"`
	// ParentCheckID is the declared suite whose failure was narrowed to this selector.
	ParentCheckID   string   `json:"parent_check_id,omitempty"`
	Tier            string   `json:"tier,omitempty"`
	Result          string   `json:"result"`
	DurationMS      int64    `json:"duration_ms"`
	CPUTimeMS       int64    `json:"cpu_time_ms,omitempty"`
	CPUSource       string   `json:"cpu_source,omitempty"`
	BudgetMS        int64    `json:"budget_ms,omitempty"`
	OverBudgetMS    int64    `json:"over_budget_ms,omitempty"`
	Reads           []string `json:"reads,omitempty"`
	ObservedReads   []string `json:"observed_reads,omitempty"`
	FailingUnits    []string `json:"failing_units,omitempty"`
	Needs           []string `json:"needs,omitempty"`
	Tools           []string `json:"tools,omitempty"`
	Remember        *bool    `json:"remember,omitempty"`
	FirstRedLanding string   `json:"first_red_landing,omitempty"`
	GateFault       bool     `json:"gate_fault,omitempty"`
	Detail          string   `json:"detail,omitempty"`
	// LogPath is the file holding the full output of the program that judged this check
	// when it failed, under the proof's log directory for the commit. Empty when no
	// output was kept.
	LogPath string `json:"log_path,omitempty"`
	// LogRef is the per-check triage or output log recorded by tillr-gate or extracted
	// from the judging program's output for this check.
	LogRef string `json:"log_ref,omitempty"`
	Stalls int    `json:"stalls,omitempty"`
	// Memory and UnboundPath are the gate's own words: "not remembered" with the path
	// whose content differs from the judged tree. Such a result is not about the tip.
	Memory      string `json:"memory,omitempty"`
	UnboundPath string `json:"unbound_path,omitempty"`
	// GoTimedOut prevents replay of a test that timed out or deadlocked, or its suite.
	GoTimedOut      bool   `json:"go_timed_out,omitempty"`
	OutputReadError string `json:"output_read_error,omitempty"`
	// RevertedBy is the trunk commit that reverted FirstRedLanding automatically, and
	// RevertRefused is why the automatic revert ended "not possible" so a fixer was filed
	// instead (docs/reference/gate.md#a-red-proof, graph design OQ-GP1). Both are empty when the
	// revert was not attempted.
	RevertedBy    string `json:"reverted_by,omitempty"`
	RevertRefused string `json:"revert_refused,omitempty"`
	// Disabled lists the tests this check's run disabled because they failed. The check
	// passed on every other test, so it is not failing.
	Disabled []DisabledTest `json:"disabled,omitempty"`
}
type GreenProof struct {
	Commit   string    `json:"commit"`
	ProvedAt time.Time `json:"proved_at"`
	// Passed names every check the green run judged passing. A trunk fixer is resolved
	// by a proof only when each check it was filed for is in this list; an older proof
	// without it resolves nothing.
	Passed []string `json:"passed,omitempty"`
	// TreeSHA is the root tree OID of Commit, so tree equality stays checkable after the
	// commit is pruned. Proofs written before the field existed omit it.
	TreeSHA string `json:"tree_sha,omitempty"`
	// CarriedFrom names the commit whose proof this one inherits across a history rewrite.
	CarriedFrom string `json:"carried_from,omitempty"`
}

type HeavyRun struct {
	RepairReproof  bool         `json:"repair_reproof,omitempty"`
	TargetedChecks []string     `json:"targeted_checks,omitempty"`
	ReusedChecks   []string     `json:"reused_checks,omitempty"`
	DurationMS     int64        `json:"duration_ms"`
	TotalCPUMS     *int64       `json:"total_cpu_ms,omitempty"`
	BaseSHA        string       `json:"base_sha"`
	TipSHA         string       `json:"tip_sha"`
	Result         string       `json:"result"`
	Checks         []HeavyCheck `json:"checks"`
	Detail         string       `json:"detail,omitempty"`
}

// Unknown reports that the proof ended without a verdict classification.
func (r HeavyRun) Unknown() bool {
	return r.Result == "unknown"
}

// ReuseCounts reports how many of the run's checks the evidence registry already held a
// pass for (reused) and how many the run itself executed. A reused check is named in
// ReusedChecks and is not counted twice.
func (r HeavyRun) ReuseCounts() (reused, executed int) {
	reusedSet := make(map[string]bool, len(r.ReusedChecks))
	for _, id := range r.ReusedChecks {
		reusedSet[id] = true
	}
	for _, check := range r.Checks {
		if check.CarriedRedFrom != "" {
			continue
		}
		if !reusedSet[check.CheckID] {
			executed++
		}
	}
	return len(reusedSet), executed
}

// HeavyRunning is <git-common-dir>/tillr-gate/heavy-running.json while a proof
// attempt holds an exclusive flock on RunningLockFile.
type HeavyRunning struct {
	BaseSHA   string    `json:"base_sha,omitempty"`
	TipSHA    string    `json:"tip_sha"`
	StartedAt time.Time `json:"started_at"`
}
type HeavyOutcome struct {
	Busy bool       `json:"busy,omitempty"`
	Runs []HeavyRun `json:"runs"`
}

// CheckWatermarkSummary is one row of the per-check watermark table exposed in HeavyStatus.
type CheckWatermarkSummary struct {
	CheckID             string    `json:"check_id"`
	Tier                string    `json:"tier,omitempty"`
	Status              string    `json:"status"`
	GreenCommit         string    `json:"green_commit,omitempty"`
	LandingsSince       int       `json:"landings_since"`
	RedSinceAt          time.Time `json:"red_since_at,omitempty"`
	EffectiveReadsCount int       `json:"effective_reads_count"`
	FixerItem           string    `json:"fixer_item,omitempty"`
}

// RedCheckEvidence classifies a recorded failure relative to the trunk and catalog.
type RedCheckEvidence struct {
	CheckID string `json:"check_id"`
	State   string `json:"state"`
}

type HeavyStatus struct {
	GreenProvedAt     time.Time               `json:"green_proved_at"`
	GreenCommit       string                  `json:"green_commit"`
	TipCommit         string                  `json:"tip_commit"`
	LandingsSince     int                     `json:"landings_since"`
	AtGreen           bool                    `json:"at_green"`
	FailingChecks     []HeavyCheck            `json:"failing_checks"`
	UnavailableChecks []HeavyCheck            `json:"unavailable_checks"`
	Overruns          []HeavyCheck            `json:"overruns"`
	DisabledCount     int                     `json:"disabled_count"`
	RedEvidence       []RedCheckEvidence      `json:"red_evidence,omitempty"`
	Watermarks        []CheckWatermarkSummary `json:"watermarks,omitempty"`
	Result            string                  `json:"result"`
	Detail            string                  `json:"detail,omitempty"`
	// Rewrite says in one line that the drain absorbed a rewrite of the trunk (a pull that
	// rebased main), when, and how many commits it mapped. Empty when none was recorded.
	Rewrite string `json:"rewrite,omitempty"`
}

type gitEnvContextKey struct{}

// WithGitEnv attaches extra NAME=value environment entries for git subprocesses.
func WithGitEnv(ctx context.Context, env []string) context.Context {
	if len(env) == 0 {
		return ctx
	}
	return context.WithValue(ctx, gitEnvContextKey{}, append([]string(nil), env...))
}

// GitEnv returns any extra NAME=value environment entries attached to ctx.
func GitEnv(ctx context.Context) []string {
	if ctx == nil {
		return nil
	}
	env, _ := ctx.Value(gitEnvContextKey{}).([]string)
	return env
}

// GitCommandContext constructs a git -C root command using any git environment
// attached via WithGitEnv, resolving git from that environment's PATH when set.
func GitCommandContext(ctx context.Context, root string, args ...string) *exec.Cmd {
	env := GitEnv(ctx)
	gitBin := "git"
	for i := len(env) - 1; i >= 0; i-- {
		if pathVal, ok := strings.CutPrefix(env[i], "PATH="); ok {
			gitBin = ""
			dirs := filepath.SplitList(pathVal)
			for _, dir := range dirs {
				if dir == "" {
					dir = "."
				}
				candidate := filepath.Join(dir, "git")
				if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
					gitBin = candidate
					break
				}
			}
			if gitBin == "" {
				gitBin = filepath.Join(string(filepath.Separator)+"nonexistent", "git")
			}
			break
		}
	}
	cmd := exec.CommandContext(ctx, gitBin, append([]string{"-C", root}, args...)...)
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	return cmd
}

// gitCommandContext configures process-group SIGTERM cancellation so a cancelled git
// subprocess (and any child git it spawns) unlinks active .lock files before exiting.
func gitCommandContext(ctx context.Context, root string, args ...string) *exec.Cmd {
	cmd := GitCommandContext(ctx, root, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		err := procgroup.Signal(cmd.Process.Pid, syscall.SIGTERM)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		if err != nil {
			return cmd.Process.Signal(syscall.SIGTERM)
		}
		return nil
	}
	cmd.WaitDelay = gitCancelGrace
	return cmd
}

func GitOutput(ctx context.Context, root string, args ...string) (string, error) {
	if out, err, handled := RevParseFast(root, args...); handled {
		if err != nil {
			return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
		}
		return strings.TrimSpace(out), nil
	}
	cmd := gitCommandContext(ctx, root, args...)
	raw, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, raw)
	}
	return strings.TrimSpace(string(raw)), nil
}
func Directory(ctx context.Context, root string) (string, error) {
	if root != "" {
		if absRoot, err := filepath.Abs(root); err == nil {
			dotGit := filepath.Join(absRoot, ".git")
			if info, err := os.Stat(dotGit); err == nil && info.IsDir() {
				if _, cerr := os.Stat(filepath.Join(dotGit, "commondir")); errors.Is(cerr, os.ErrNotExist) {
					if _, herr := os.Stat(filepath.Join(dotGit, "HEAD")); herr == nil {
						return filepath.Join(dotGit, "tillr-gate"), nil
					}
				}
			}
		}
	}
	common, err := GitOutput(ctx, root, "rev-parse", "--path-format=absolute", "--git-common-dir")
	return filepath.Join(common, "tillr-gate"), err
}
func Green(ctx context.Context, root string) (string, error) {
	if root != "" {
		dotGit := filepath.Join(root, ".git")
		if info, err := os.Stat(dotGit); err == nil && info.IsDir() {
			if _, rerr := os.Stat(filepath.Join(dotGit, filepath.FromSlash(GreenRef))); errors.Is(rerr, os.ErrNotExist) {
				if _, perr := os.Stat(filepath.Join(dotGit, "packed-refs")); errors.Is(perr, os.ErrNotExist) {
					return "", nil
				}
			}
		}
	}
	// show-ref --verify exits 1 only for an absent pointer; other git failures are faults.
	cmd := gitCommandContext(ctx, root, "show-ref", "--verify", "--quiet", GreenRef)
	_, err := cmd.Output()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() == 1 {
			return "", nil
		}
		return "", fmt.Errorf("reading %s: %w", GreenRef, err)
	}
	return GitOutput(ctx, root, "rev-parse", GreenRef+"^{commit}")
}
func Landings(ctx context.Context, root, storePath, base, tip string) ([]string, error) {
	rev := tip
	if base != "" {
		rev = base + ".." + tip
	}
	raw, err := GitOutput(ctx, root, "rev-list", "--first-parent", "--reverse", rev)
	if err != nil {
		return nil, err
	}
	commits := strings.Fields(raw)
	if storePath == "" {
		return commits, nil
	}
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	landed := map[string]bool{}
	err = s.ReadTx(ctx, func(reader *store.Reader) error {
		rows, err := reader.Query(`SELECT trunk_after FROM landings WHERE result = 'landed'`)
		if err != nil {
			// A store that has never linked the land writer has no landing history.
			if strings.Contains(err.Error(), "no such table: landings") {
				return nil
			}
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var sha string
			if err := rows.Scan(&sha); err != nil {
				return err
			}
			landed[sha] = true
		}
		if err := rows.Err(); err != nil {
			return err
		}
		// A landing recorded under a sha a rewrite replaced counts at the new sha.
		for old := range landed {
			now, err := RewriteResolve(reader, old)
			if err != nil {
				return err
			}
			if now != old {
				landed[now] = true
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	selected := []string{}
	for _, sha := range commits {
		if landed[sha] {
			selected = append(selected, sha)
		}
	}
	return selected, nil
}

// ReadCheckTiers returns the declared gate tier ("fast", "heavy", "live", etc.)
// for each check declaration under root's configured checks directory.
func ReadCheckTiers(root string) (map[string]string, error) {
	tiers := map[string]string{}
	if root == "" {
		return tiers, nil
	}
	configured, err := settings.ReadChecksDir(root)
	if err != nil {
		return tiers, err
	}
	checksDir := filepath.Join(root, filepath.FromSlash(configured))
	entries, err := os.ReadDir(checksDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return tiers, err
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(checksDir, entry.Name()))
		if err != nil {
			return tiers, err
		}
		var decl struct {
			ID   string `json:"id"`
			Tier string `json:"tier"`
		}
		if err := json.Unmarshal(raw, &decl); err != nil {
			continue
		}
		if decl.ID != "" && decl.Tier != "" {
			tiers[decl.ID] = decl.Tier
		}
	}
	return tiers, nil
}

// ResolveCheckTier returns the gate tier for check, preferring its recorded Tier,
// then its check declaration in tiers, and defaulting to "heavy".
func ResolveCheckTier(tiers map[string]string, check HeavyCheck) string {
	if check.Tier != "" {
		return check.Tier
	}
	if t := tiers[check.CheckID]; t != "" {
		return t
	}
	return "heavy"
}

// ReadStatus reads the ref and the last atomic run report. It does not read the
// retired watermark. A missing report is visibly unjudged, not an invented pass.
func ReadStatus(ctx context.Context, root, storePath string) (HeavyStatus, error) {
	return ReadStatusForBranch(ctx, root, storePath, "")
}

// ReadStatusForBranch reads heavy status against trunkBranch when given, avoiding
// a fresh .tillr.toml read on a running loop whose trunk branch is fixed at startup.
func ReadStatusForBranch(ctx context.Context, root, storePath, trunkBranch string) (HeavyStatus, error) {
	status := HeavyStatus{Result: "unjudged", FailingChecks: []HeavyCheck{}, UnavailableChecks: []HeavyCheck{}, Overruns: []HeavyCheck{}}
	dir, err := Directory(ctx, root)
	if err != nil {
		return status, err
	}
	status.GreenCommit, err = Green(ctx, root)
	if err != nil {
		return status, err
	}
	rawProof, e := os.ReadFile(filepath.Join(dir, "green-"+status.GreenCommit+".json"))
	if os.IsNotExist(e) {
		// Older runners recorded one proof; accept it only when its commit
		// matches the pointer, just as with commit-specific evidence.
		rawProof, e = os.ReadFile(filepath.Join(dir, "green.json"))
	}
	if e == nil {
		var proof GreenProof
		if e = json.Unmarshal(rawProof, &proof); e != nil {
			return status, e
		}
		if proof.Commit == status.GreenCommit {
			status.GreenProvedAt = proof.ProvedAt
		}
	} else if !os.IsNotExist(e) {
		return status, e
	}
	trunkRef := "refs/heads/" + settings.DefaultTrunkBranch
	if trunkBranch != "" {
		if strings.HasPrefix(trunkBranch, "refs/") {
			trunkRef = trunkBranch
		} else {
			trunkRef = "refs/heads/" + trunkBranch
		}
	} else {
		cfg, err := settings.Read(root)
		if err != nil {
			return status, err
		}
		trunkRef = cfg.TrunkRef()
	}
	status.TipCommit, err = GitOutput(ctx, root, "rev-parse", trunkRef+"^{commit}")
	if err != nil {
		return status, err
	}
	status.DisabledCount = readDisabledCount(ctx, root, status.TipCommit)
	head, err := GitOutput(ctx, root, "rev-parse", "HEAD")
	if err != nil {
		return status, err
	}
	status.AtGreen = head == status.GreenCommit
	greenIsAncestor := true
	if status.GreenCommit != "" {
		if _, err = GitOutput(ctx, root, "merge-base", "--is-ancestor", status.GreenCommit, status.TipCommit); err != nil {
			greenIsAncestor = false
		}
	}
	if tr, stepErr := Step(ctx, StateGreenRefAbsent, EventEvaluateGreenRef, EvaluateGreenRefInput{
		GreenCommit: status.GreenCommit,
		TipCommit:   status.TipCommit,
		IsAncestor:  greenIsAncestor,
	}, DefaultHandlers{}); stepErr == nil {
		if out, ok := tr.Output.(EvaluateGreenRefOutput); ok && out.Detail != "" {
			status.Detail = out.Detail
		}
	}
	if status.Detail == "" {
		landings, err := Landings(ctx, root, storePath, status.GreenCommit, status.TipCommit)
		if err != nil {
			return status, err
		}
		status.LandingsSince = len(landings)
	}
	if storePath != "" {
		if status.Rewrite, err = rewriteLine(ctx, storePath); err != nil {
			return status, err
		}
	}
	rewriteDetail := status.Detail
	running, active, err := readRunning(dir)
	if err != nil {
		return status, err
	}
	raw, err := os.ReadFile(filepath.Join(dir, "heavy.json"))
	if err != nil && !os.IsNotExist(err) {
		return status, err
	}
	tiers, catalogErr := ReadCheckTiers(root)
	var run HeavyRun
	var runResult, runDetail string
	if err == nil {
		if err = json.Unmarshal(raw, &run); err != nil {
			return status, err
		}
		runResult = run.Result
		runDetail = run.Detail
		for _, check := range run.Checks {
			classified := classifyCheck(checkresult.Observation{Check: check.CheckID, Source: checkresult.HeavyCheckWord, Word: check.Result})
			if classified.Outcome == checkresult.Fail {
				if check.Tier == "" {
					check.Tier = ResolveCheckTier(tiers, check)
				}
				status.FailingChecks = append(status.FailingChecks, check)
			}
			if classified.Outcome == checkresult.Unavailable {
				status.UnavailableChecks = append(status.UnavailableChecks, check)
			}
			if check.OverBudgetMS > 0 {
				status.Overruns = append(status.Overruns, check)
			}
		}
	}
	if tr, stepErr := Step(ctx, StateUnjudged, EventProjectStatus, ProjectStatusInput{
		ActiveRunning: active,
		RunResult:     runResult,
		RunDetail:     runDetail,
		RewriteDetail: rewriteDetail,
		RunningTip:    running.TipSHA,
	}, DefaultHandlers{}); stepErr == nil {
		if out, ok := tr.Output.(ProjectStatusOutput); ok {
			status.Result = out.Result
			status.Detail = out.Detail
		}
	}
	var proofChecks map[string]CheckWatermark
	if _, statErr := os.Stat(filepath.Join(dir, CheckWatermarksFile)); statErr == nil {
		activeChecks, _ := ReadActiveHeavyDeclarations(root)
		wm, wmErr := ReadCheckWatermarks(ctx, root, dir, storePath, activeChecks)
		if wmErr != nil && len(wm.Checks) == 0 {
			return status, wmErr
		}
		proofChecks = wm.Checks
		if len(wm.Checks) > 0 {
			ids := make([]string, 0, len(wm.Checks))
			for id := range wm.Checks {
				ids = append(ids, id)
			}
			slices.Sort(ids)
			landingsCache := make(map[string]int)
			summaries := make([]CheckWatermarkSummary, 0, len(ids))
			for _, id := range ids {
				c := wm.Checks[id]
				landingsSince := 0
				from := c.GreenCommit
				if from == "" {
					from = c.RedSinceCommit
				}
				if from != "" && status.TipCommit != "" && from != status.TipCommit {
					if cached, ok := landingsCache[from]; ok {
						landingsSince = cached
					} else {
						if _, ancErr := GitOutput(ctx, root, "merge-base", "--is-ancestor", from, status.TipCommit); ancErr == nil {
							if landings, lErr := Landings(ctx, root, storePath, from, status.TipCommit); lErr == nil {
								landingsSince = len(landings)
							}
						}
						landingsCache[from] = landingsSince
					}
				}
				effCount := len(c.EffectiveReads)
				if effCount == 0 {
					effCount = len(EffectiveCheckReads(c.Status, c.Reads, c.ObservedReads))
				}
				tier := tiers[c.CheckID]
				if tier == "" {
					tier = "heavy"
				}
				summaries = append(summaries, CheckWatermarkSummary{
					CheckID:             c.CheckID,
					Tier:                tier,
					Status:              c.Status,
					GreenCommit:         c.GreenCommit,
					LandingsSince:       landingsSince,
					RedSinceAt:          c.RedSinceAt,
					EffectiveReadsCount: effCount,
					FixerItem:           c.FixerItem,
				})
			}
			status.Watermarks = summaries
			clearedStaleFailure := false
			retained := status.FailingChecks[:0]
			for _, failed := range status.FailingChecks {
				if isNamedGoTestSelectorID(failed.CheckID) {
					retained = append(retained, failed)
					continue
				}
				watermark, ok := wm.Checks[failed.CheckID]
				if ok && watermark.Status == "green" && watermark.GreenCommit != "" &&
					failed.FirstRedLanding != "" && watermark.GreenCommit != failed.FirstRedLanding {
					if _, ancErr := GitOutput(ctx, root, "merge-base", "--is-ancestor", failed.FirstRedLanding, watermark.GreenCommit); ancErr == nil {
						clearedStaleFailure = true
						continue
					}
				}
				retained = append(retained, failed)
			}
			status.FailingChecks = retained
			present := make(map[string]bool, len(status.FailingChecks))
			for _, failed := range status.FailingChecks {
				present[failed.CheckID] = true
			}
			for _, s := range summaries {
				if s.Status == "red" && !present[s.CheckID] {
					status.FailingChecks = append(status.FailingChecks, HeavyCheck{
						CheckID:         s.CheckID,
						Tier:            s.Tier,
						FirstRedLanding: wm.Checks[s.CheckID].RedSinceCommit,
						Result:          "fail",
					})
				}
			}
			if clearedStaleFailure && status.Result == "red" && len(status.FailingChecks) == 0 && len(status.UnavailableChecks) == 0 {
				status.Result = "green"
				status.Detail = ""
			}
		}
	}
	if catalogErr != nil {
		tiers = nil
	}
	status.projectRedEvidence(ctx, root, run.TipSHA, tiers, proofChecks)
	health, err := ReadTrunkHealth(ctx, root, storePath, trunkRef)
	if err != nil {
		return status, err
	}
	if health.Green {
		status.Result = "green"
	} else if _, observed := health.RedAge(time.Now()); observed {
		status.Result = "red"
	}
	return status, nil
}

// NamedSelectorAffected compares the same selector's inputs on ancestor trees.
// Without selector-specific reads, every tree change is potentially relevant.
func NamedSelectorAffected(ctx context.Context, root, from, tip string, reads []string) (bool, error) {
	if _, err := GitOutput(ctx, root, "merge-base", "--is-ancestor", from, tip); err != nil {
		return true, err
	}
	paths, err := GitCommandContext(ctx, root, "diff", "--name-only", "--no-renames", "-z", from, tip, "--").Output()
	if err != nil {
		return true, err
	}
	overlap, _ := ScopesOverlap(strings.Split(string(paths), "\x00"), reads)
	return overlap, nil
}

// NamedSelectorProofCovers validates the recorded tree and both ancestry edges
// before carrying an exact pass beyond the tree that actually ran the test.
func NamedSelectorProofCovers(ctx context.Context, root, tip, tree, redTip string, proof CheckWatermark) bool {
	if proof.Status != "green" || tree == "" || proof.GreenTreeSHA == "" || proof.GreenCommit == "" || redTip == "" {
		return false
	}
	if _, err := GitOutput(ctx, root, "merge-base", "--is-ancestor", redTip, proof.GreenCommit); err != nil {
		return false
	}
	if actual, err := GitOutput(ctx, root, "rev-parse", proof.GreenCommit+"^{tree}"); err != nil || actual != proof.GreenTreeSHA {
		return false
	}
	if _, err := GitOutput(ctx, root, "merge-base", "--is-ancestor", proof.GreenCommit, tip); err != nil {
		return false
	}
	if proof.GreenTreeSHA == tree {
		return true
	}
	if proof.Remember != nil && !*proof.Remember {
		return false
	}
	affected, err := NamedSelectorAffected(ctx, root, proof.GreenCommit, tip, proof.Reads)
	return err == nil && !affected
}

func (s *HeavyStatus) projectRedEvidence(ctx context.Context, root, runTip string, tiers map[string]string, checks map[string]CheckWatermark) {
	if len(s.FailingChecks) == 0 {
		return
	}
	trees := map[string]string{}
	treeAt := func(commit string) string {
		if commit == "" {
			return ""
		}
		if tree, ok := trees[commit]; ok {
			return tree
		}
		tree, _ := GitOutput(ctx, root, "rev-parse", commit+"^{tree}")
		trees[commit] = tree
		return tree
	}
	currentTree := treeAt(s.TipCommit)
	live := s.FailingChecks[:0]
	states := map[string]string{}
	closed := false
	for _, check := range s.FailingChecks {
		state := "live-red"
		if isNamedGoTestSelectorID(check.CheckID) {
			judged := check.CarriedRedFrom
			if judged == "" {
				judged = runTip
			}
			wm := checks[check.CheckID]
			if wm.Status == "red" {
				if wm.LastJudgedCommit != "" {
					judged = wm.LastJudgedCommit
				} else if judged == "" {
					judged = wm.RedSinceCommit
				}
			}
			parent := checks[check.ParentCheckID]
			if NamedSelectorProofCovers(ctx, root, s.TipCommit, currentTree, judged, wm) ||
				(parent.Status == "green" && parent.GreenCommit != "" && NamedSelectorProofCovers(ctx, root, s.TipCommit, parent.GreenTreeSHA, judged, parent)) {
				closed = true
				state = "historical-red"
			}
			if currentTree == "" || treeAt(judged) != currentTree {
				state = "historical-red"
			}
		} else if tiers != nil && tiers[check.CheckID] == "" {
			state = "out-of-catalog"
		}
		if state == "live-red" {
			live = append(live, check)
		}
		if _, seen := states[check.CheckID]; !seen {
			s.RedEvidence = append(s.RedEvidence, RedCheckEvidence{CheckID: check.CheckID, State: state})
			states[check.CheckID] = state
		}
	}
	s.FailingChecks = live
	for i, wm := range s.Watermarks {
		if wm.Status == "red" && states[wm.CheckID] == "historical-red" {
			s.Watermarks[i].Status = "historical-red"
		}
	}
	if closed && s.GreenCommit == s.TipCommit && len(live) == 0 && len(s.UnavailableChecks) == 0 && s.Result == "red" {
		s.Result, s.Detail = "green", ""
	}
}

func readRunning(dir string) (HeavyRunning, bool, error) {
	lock, err := os.Open(filepath.Join(dir, RunningLockFile))
	if os.IsNotExist(err) {
		return HeavyRunning{}, false, nil
	}
	if err != nil {
		return HeavyRunning{}, false, err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err == nil {
		_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
		return HeavyRunning{}, false, nil
	} else if err != syscall.EWOULDBLOCK && err != syscall.EAGAIN {
		return HeavyRunning{}, false, err
	}
	raw, err := os.ReadFile(filepath.Join(dir, RunningFile))
	if os.IsNotExist(err) {
		return HeavyRunning{}, false, nil
	}
	if err != nil {
		return HeavyRunning{}, false, err
	}
	var running HeavyRunning
	if err := json.Unmarshal(raw, &running); err != nil {
		return HeavyRunning{}, false, err
	}
	return running, true, nil
}

// rewriteLine is the one-line note of the latest absorbed rewrite, or "" when none.
func rewriteLine(ctx context.Context, storePath string) (string, error) {
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return "", err
	}
	defer s.Close()
	line := ""
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		a, ok, err := LatestRewrite(r)
		if ok {
			line = a.Line()
		}
		return err
	})
	return line, err
}

func readDisabledCount(ctx context.Context, root, tipCommit string) int {
	if root == "" {
		return 0
	}
	if tipCommit == "" {
		cfg, err := settings.Read(root)
		if err != nil {
			return 0
		}
		list, err := disabledtests.Load(filepath.Join(root, filepath.FromSlash(cfg.DisabledTestsPath())))
		if err != nil {
			return 0
		}
		return len(list.Disabled)
	}
	relPath := (settings.Settings{}).DisabledTestsPath()
	if toml, err := GitOutput(ctx, root, "show", tipCommit+":.tillr.toml"); err == nil {
		if dir, derr := os.MkdirTemp("", "heavy-status-cfg-"); derr == nil {
			defer os.RemoveAll(dir)
			if os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte(toml), 0o644) == nil {
				if cfg, rerr := settings.Read(dir); rerr == nil {
					relPath = cfg.DisabledTestsPath()
				}
			}
		}
	}
	cmd := gitCommandContext(ctx, root, "show", tipCommit+":"+filepath.ToSlash(relPath))
	raw, err := cmd.Output()
	if err != nil {
		return 0
	}
	list, err := disabledtests.Parse(raw)
	if err != nil {
		return 0
	}
	return len(list.Disabled)
}
