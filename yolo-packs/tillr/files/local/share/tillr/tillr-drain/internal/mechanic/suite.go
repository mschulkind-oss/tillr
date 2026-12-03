package mechanic

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/procguard"
)

// SuiteRunLimitPerRun is the hard per-mechanic-run cap on mechanic-suite invocations.
const SuiteRunLimitPerRun = 3

// SuiteOptions configures one isolated sharded suite run by `tillr drain mechanic-suite`.
type SuiteOptions struct {
	StorePath      string
	RootDir        string
	LaneRoot       string
	ItemID         string
	MechanicRunID  string
	Commit         string
	Module         string
	Checks         []string
	GateBin        string
	CgroupMount    string
	ProcSelfCgroup string
	// Runner is an optional test hook overriding command execution after priority placement.
	Runner func(ctx context.Context, cmd *exec.Cmd, class procguard.ProcessClass) error
}

// SuiteResult is the structured JSON output of `tillr drain mechanic-suite`.
type SuiteResult struct {
	ItemID        string   `json:"item_id"`
	MechanicRunID string   `json:"mechanic_run_id"`
	NodeDir       string   `json:"node_dir"`
	TreeSHA       string   `json:"tree_sha"`
	ProcessClass  string   `json:"process_class"`
	PriorityMech  string   `json:"priority_mechanism"`
	Checks        []string `json:"checks,omitempty"`
	Result        string   `json:"result"`
	DurationMS    int64    `json:"duration_ms"`
	UsageInRun    int      `json:"usage_in_run"`
	LimitInRun    int      `json:"limit_in_run"`
	Output        string   `json:"output,omitempty"`
}

// SuiteProcessClass returns repair for trunk fixer items and worker for ordinary items
// per docs/reference/gate-test-capacity.md and tillr-mechanic-escalation.md §4.2.2.
func SuiteProcessClass(itemID string) procguard.ProcessClass {
	if strings.HasPrefix(itemID, "fixer-main-") {
		return procguard.ProcessClassRepair
	}
	return procguard.ProcessClassWorker
}

// RunSuite stages <lane-root>/<item-id>/nodes/suite-<seq>/worktree, enforces the
// 3-invocations-per-run cap, applies GOMAXPROCS=1 and repair/worker priority placement,
// never writes gate.verdict or refs/tillr/green, and removes suite-<seq> on exit.
func RunSuite(ctx context.Context, opts SuiteOptions) (SuiteResult, error) {
	if opts.MechanicRunID == "" {
		opts.MechanicRunID = os.Getenv("TILLR_RUN_ID")
	}
	if opts.ItemID == "" {
		opts.ItemID = os.Getenv("TILLR_ITEM_ID")
	}
	if opts.RootDir == "" {
		if opts.StorePath != "" {
			tillrDir := filepath.Dir(opts.StorePath)
			if filepath.Base(tillrDir) == ".tillr" {
				opts.RootDir = filepath.Dir(tillrDir)
			}
		}
		if opts.RootDir == "" {
			opts.RootDir = "."
		}
	}
	if opts.StorePath == "" {
		opts.StorePath = filepath.Join(opts.RootDir, ".tillr", "state.db")
	}
	if opts.LaneRoot == "" {
		opts.LaneRoot = filepath.Join(opts.RootDir, ".tillr", "lanes")
	}

	refuse := func(usage int, reason string) error {
		_ = RecordAction(context.Background(), opts.StorePath, ActionPayload{
			MechanicRunID: opts.MechanicRunID,
			ItemID:        opts.ItemID,
			Ability:       AbilityRunSuite,
			Outcome:       OutcomeRefused,
			UsageInRun:    usage,
			LimitInRun:    SuiteRunLimitPerRun,
			Checks:        opts.Checks,
			Reason:        reason,
		})
		return drainmodel.Usagef("%s", reason)
	}

	if strings.TrimSpace(opts.ItemID) == "" {
		return SuiteResult{}, refuse(0, "mechanic-suite requires --item <item-id> (or TILLR_ITEM_ID)")
	}
	if strings.TrimSpace(opts.MechanicRunID) == "" {
		return SuiteResult{}, refuse(0, "mechanic-suite requires --mechanic-run-id <run-id> (or TILLR_RUN_ID)")
	}

	priorUsage, err := CountAbilityUsage(ctx, opts.StorePath, opts.MechanicRunID, AbilityRunSuite)
	if err != nil {
		return SuiteResult{}, err
	}
	if priorUsage >= SuiteRunLimitPerRun {
		return SuiteResult{}, refuse(priorUsage, fmt.Sprintf("run-suite limit of %d invocations per mechanic run reached", SuiteRunLimitPerRun))
	}

	repoDir := filepath.Join(opts.LaneRoot, opts.ItemID, "worktree")
	if _, err := os.Stat(repoDir); err != nil {
		repoDir = opts.RootDir
	}
	commitRef := opts.Commit
	if commitRef == "" {
		commitRef = "HEAD"
	}
	shaOut, err := exec.CommandContext(ctx, "git", "-C", repoDir, "rev-parse", "--verify", commitRef+"^{commit}").CombinedOutput()
	if err != nil {
		return SuiteResult{}, refuse(priorUsage, fmt.Sprintf("cannot resolve commit %q in %s: %v (%s)", commitRef, repoDir, err, strings.TrimSpace(string(shaOut))))
	}
	resolvedSHA := strings.TrimSpace(string(shaOut))

	nodesDir := filepath.Join(opts.LaneRoot, opts.ItemID, "nodes")
	if err := os.MkdirAll(nodesDir, 0o755); err != nil {
		return SuiteResult{}, err
	}
	seq := nextSuiteSeq(nodesDir, priorUsage+1)
	nodeDir := filepath.Join(nodesDir, fmt.Sprintf("suite-%d", seq))
	worktreeDir := filepath.Join(nodeDir, "worktree")
	scratchDir := filepath.Join(nodeDir, "scratch")
	if err := os.MkdirAll(scratchDir, 0o755); err != nil {
		return SuiteResult{}, err
	}

	addOut, err := exec.CommandContext(ctx, "git", "-C", repoDir, "worktree", "add", "--detach", worktreeDir, resolvedSHA).CombinedOutput()
	if err != nil {
		_ = os.RemoveAll(nodeDir)
		return SuiteResult{}, fmt.Errorf("staging suite worktree %s: %w (%s)", worktreeDir, err, strings.TrimSpace(string(addOut)))
	}

	// Always remove suite-<seq> on pass, fail, or cancellation.
	defer func() {
		_ = exec.Command("git", "-C", repoDir, "worktree", "remove", "--force", worktreeDir).Run()
		_ = os.RemoveAll(nodeDir)
		_ = exec.Command("git", "-C", repoDir, "worktree", "prune").Run()
	}()

	class := SuiteProcessClass(opts.ItemID)
	prio := procguard.InitProcessPriority(opts.StorePath, opts.CgroupMount, opts.ProcSelfCgroup)
	defer prio.Close()

	module := opts.Module
	if module == "" {
		module = "tools/tillr-drain"
	}
	checks := append([]string(nil), opts.Checks...)
	if len(checks) == 0 {
		checks = []string{module}
	}

	gateBin := resolveGateBin(opts.GateBin)

	var cmd *exec.Cmd
	if len(opts.Checks) > 0 && opts.Module == "" {
		args := append([]string{"test", "-p", "1", "-timeout", "600s"}, opts.Checks...)
		cmd = exec.CommandContext(ctx, "go", args...)
		cmd.Dir = worktreeDir
	} else {
		cmd = exec.CommandContext(ctx, gateBin, "shards", module, "--scratch", scratchDir)
		cmd.Dir = worktreeDir
	}
	cmd.Env = suiteSubprocessEnv(os.Environ(), scratchDir)

	var outBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &outBuf

	if err := prio.ApplyToCmd(cmd, class, ""); err != nil {
		return SuiteResult{}, err
	}

	start := time.Now()
	var runErr error
	if opts.Runner != nil {
		runErr = opts.Runner(ctx, cmd, class)
	} else {
		runErr = cmd.Run()
	}
	durationMS := time.Since(start).Milliseconds()

	resultStatus := "pass"
	if ctx.Err() != nil {
		resultStatus = "cancelled"
	} else if runErr != nil {
		resultStatus = "fail"
	}

	usage := priorUsage + 1
	summary := fmt.Sprintf("mechanic-suite (%s) on %s: %s (%dms)", class, resolvedSHA[:minLen(len(resolvedSHA), 12)], resultStatus, durationMS)
	if recErr := RecordAction(context.Background(), opts.StorePath, ActionPayload{
		MechanicRunID: opts.MechanicRunID,
		ItemID:        opts.ItemID,
		Ability:       AbilityRunSuite,
		Outcome:       OutcomeOK,
		UsageInRun:    usage,
		LimitInRun:    SuiteRunLimitPerRun,
		TreeSHA:       resolvedSHA,
		Checks:        checks,
		Result:        resultStatus,
		DurationMS:    durationMS,
		Summary:       summary,
	}); recErr != nil {
		return SuiteResult{}, recErr
	}

	res := SuiteResult{
		ItemID:        opts.ItemID,
		MechanicRunID: opts.MechanicRunID,
		NodeDir:       nodeDir,
		TreeSHA:       resolvedSHA,
		ProcessClass:  string(class),
		PriorityMech:  prio.Mechanism(),
		Checks:        checks,
		Result:        resultStatus,
		DurationMS:    durationMS,
		UsageInRun:    usage,
		LimitInRun:    SuiteRunLimitPerRun,
		Output:        outBuf.String(),
	}
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	if runErr != nil {
		return res, drainmodel.Externalf("mechanic-suite failed: %v", runErr)
	}
	return res, nil
}

func nextSuiteSeq(nodesDir string, minSeq int) int {
	seq := minSeq
	if seq < 1 {
		seq = 1
	}
	for {
		cand := filepath.Join(nodesDir, "suite-"+strconv.Itoa(seq))
		if _, err := os.Stat(cand); os.IsNotExist(err) {
			return seq
		}
		seq++
	}
}

func isExecutableFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir() && info.Mode()&0o111 != 0
}

func isShimPathEntry(entry string) bool {
	clean := filepath.ToSlash(filepath.Clean(entry))
	return strings.HasSuffix(clean, "/shims/bin") || strings.Contains(clean, "/shims/bin/") ||
		strings.HasSuffix(clean, "/triage-bin") || strings.Contains(clean, "/triage-bin/")
}

func stripShimPATH(pathVal string) string {
	if pathVal == "" {
		return ""
	}
	parts := filepath.SplitList(pathVal)
	kept := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" || isShimPathEntry(p) {
			continue
		}
		kept = append(kept, p)
	}
	return strings.Join(kept, string(os.PathListSeparator))
}

func resolveGateBin(explicit string) string {
	if explicit != "" {
		return explicit
	}
	if exe, err := os.Executable(); err == nil {
		cand := filepath.Join(filepath.Dir(exe), "tillr-gate")
		if isExecutableFile(cand) {
			return cand
		}
	}
	if installRoot := os.Getenv("TILLR_INSTALL_ROOT"); installRoot != "" {
		cand := filepath.Join(installRoot, "tillr-gate")
		if isExecutableFile(cand) {
			return cand
		}
	}
	for _, dir := range filepath.SplitList(stripShimPATH(os.Getenv("PATH"))) {
		if dir == "" {
			continue
		}
		cand := filepath.Join(dir, "tillr-gate")
		if isExecutableFile(cand) {
			return cand
		}
	}
	return "tillr-gate"
}

func suiteSubprocessEnv(base []string, scratchDir string) []string {
	strip := map[string]bool{
		"TILLR_RUN_ID":       true,
		"TILLR_RUN_EXEC_ID":  true,
		"TILLR_SQLITE_TRACE": true,
	}
	out := make([]string, 0, len(base)+2)
	for _, e := range base {
		k, v, ok := strings.Cut(e, "=")
		if !ok || strip[k] {
			continue
		}
		if k == "PATH" {
			v = stripShimPATH(v)
		}
		out = append(out, k+"="+v)
	}
	out = setEnvValue(out, "GOMAXPROCS", "1")
	out = setEnvValue(out, "TMPDIR", scratchDir)
	return out
}

func setEnvValue(env []string, key, val string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	replaced := false
	for _, e := range env {
		if strings.HasPrefix(e, prefix) {
			if !replaced {
				out = append(out, prefix+val)
				replaced = true
			}
			continue
		}
		out = append(out, e)
	}
	if !replaced {
		out = append(out, prefix+val)
	}
	return out
}

func minLen(a, b int) int {
	if a < b {
		return a
	}
	return b
}
