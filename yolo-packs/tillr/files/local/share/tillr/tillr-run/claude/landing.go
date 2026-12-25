package claude

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr-run/tmpspill"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/settings"
)

const (
	landTool        = "mcp__tillr__land"
	obstacleTool    = "mcp__tillr__obstacle"
	noChangeTool    = "mcp__tillr__no_change"
	surfaceWorkTool = "mcp__tillr__surface_work"
	rebaseTrunkTool = "mcp__tillr__rebase_trunk"
	serverName      = "tillr"
	tailWindow      = 1 << 20 // the window Claude Code scans for a deferred-tool marker

	MaxOutsideWorkPerCall          = 16
	MaxOutsideWorkTitleBytes       = 200
	MaxOutsideWorkWordsBytes       = 16 * 1024
	MaxOutsideWorkCauseKeyBytes    = 160
	MaxOutsideWorkPaths            = 32
	MaxOutsideWorkCriteria         = 4
	MaxOutsideWorkCriterionBytes   = 500
	MaxOutsideWorkBlockReasonBytes = 200
	surfaceWorkCallsFile           = "surface-work-calls.json"

	instructions = "`mcp__tillr__land` is the brief's `land` call and `mcp__tillr__obstacle` is its `obstacle` call. " +
		"Call one of them by itself, never in a batch with another tool. The call returns at once when a " +
		"check you can fix fails. Otherwise this session ends with the call open, and the gate's answer " +
		"arrives later as that call's result."
)

// ObstacleRequired maps each closed obstacle kind to its required uppercase field names.
var ObstacleRequired = map[string][]string{
	"access":     {"MISSING", "EVIDENCE"},
	"definition": {"CRITERIA", "EVIDENCE"},
	"trunk":      {"CHECKS", "BASE"},
	"tooling":    {"COMMAND", "EVIDENCE", "PATHS"},
	"seat":       {"TRIED", "MISSING"},
	"owner":      {"QUESTION"},
}

var obstacleRequired = ObstacleRequired

// ObstacleOptional maps a kind to its optional uppercase field names: a report may carry
// them, and omitting one never makes the obstacle incomplete.
var ObstacleOptional = map[string][]string{
	"access":     {"CONDITION"},
	"definition": {"DECISIONS"},
}

var obstacleFields = []string{
	"criteria", "evidence", "decisions", "paths", "checks", "base", "command", "tried", "missing", "question", "condition",
}

var (
	savedWordsRe        = regexp.MustCompile(`(?m)^## Saved (?:idea|request) words \(verbatim; \d+ bytes\)$`)
	savedRequestWordsRe = regexp.MustCompile(`(?m)^## Saved request words \(verbatim; \d+ bytes\)\n`)
	unchangedRe         = regexp.MustCompile(`(?m)^## Workflow node\n\nRun only node .+ on the .+ seat; access: write\.\nAn unchanged piece may finish without a commit\.$`)
	nodeNoChgRe         = regexp.MustCompile(`(?m)^\nRun only node .+ on the .+ seat; access: (?:read_only|write)\.\nA reproduced no-change finding may finish with no_change\.$`)
	plainNoChgRe        = regexp.MustCompile(`(?m)^A reproduced no-change finding may finish with no_change\.$`)
	replyOnlyRe         = regexp.MustCompile(`(?m)^A reply-only comment run may finish without a commit\.$`)
	shSafeRe            = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)
)

// RefusalError indicates a local ending-tool validation failure that the
// model can fix in-turn.
type RefusalError struct {
	msg string
}

func (e *RefusalError) Error() string { return e.msg }

type refusalError = RefusalError

// ReadJSONRecord reads a JSON object from path, returning (nil, nil) when the
// file does not exist.
func ReadJSONRecord(path string) (map[string]any, error) {
	return readRecord(path)
}

func readRecord(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func blocks(row map[string]any) []map[string]any {
	msg, ok := row["message"].(map[string]any)
	if !ok {
		return nil
	}
	content, ok := msg["content"].([]any)
	if !ok {
		return nil
	}
	out := make([]map[string]any, 0, len(content))
	for _, item := range content {
		if b, ok := item.(map[string]any); ok {
			out = append(out, b)
		}
	}
	return out
}

func readTranscriptRows(path string, tail int64) ([]map[string]any, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("reading transcript %s: %w", path, err)
	}
	defer f.Close()

	if tail > 0 {
		size, err := f.Seek(0, io.SeekEnd)
		if err != nil {
			return nil, fmt.Errorf("reading transcript %s: %w", path, err)
		}
		start := size - tail
		if start < 0 {
			start = 0
		}
		if _, err := f.Seek(start, io.SeekStart); err != nil {
			return nil, fmt.Errorf("reading transcript %s: %w", path, err)
		}
		r := bufio.NewReader(f)
		if size > tail {
			// Discard partial first line.
			_, _ = r.ReadBytes('\n')
		}
		rows, err := scanJSONRows(r)
		if err != nil {
			return rows, fmt.Errorf("reading transcript %s: %w", path, err)
		}
		return rows, nil
	}
	rows, err := scanJSONRows(bufio.NewReader(f))
	if err != nil {
		return rows, fmt.Errorf("reading transcript %s: %w", path, err)
	}
	return rows, nil
}

func scanJSONRows(r *bufio.Reader) ([]map[string]any, error) {
	var out []map[string]any
	for {
		line, err := r.ReadBytes('\n')
		if trimmed := strings.TrimSpace(string(line)); trimmed != "" {
			var row map[string]any
			if uErr := json.Unmarshal([]byte(trimmed), &row); uErr != nil {
				return out, fmt.Errorf("malformed JSON line: %w", uErr)
			}
			if row == nil {
				return out, errors.New("malformed JSON line: expected object")
			}
			out = append(out, row)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return out, err
		}
	}
	return out, nil
}

func answered(transcript, callID string) (bool, error) {
	if callID == "" {
		return false, nil
	}
	if transcript == "" {
		return false, errors.New("missing transcript path")
	}
	rows, err := readTranscriptRows(transcript, 0)
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		for _, b := range blocks(row) {
			if strField(b, "type") == "tool_result" && strField(b, "tool_use_id") == callID {
				return true, nil
			}
		}
	}
	return false, nil
}

func strField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
}

func gitRun(cwd string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = cwd
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// HeadOf returns the resolved HEAD commit SHA of cwd.
func HeadOf(cwd string) (string, error) {
	return headOf(cwd)
}

// DirtyPaths returns tracked modified, staged, and untracked non-ignored paths in cwd.
func DirtyPaths(cwd string) ([]string, error) {
	return dirtyPaths(cwd)
}

const maxOfferCheckInlineBytes = 30000

// Leave a minute for process cleanup and delivering the hook verdict before Claude Code's 600s wall.
const preToolUseOfferCheckTimeout = 9 * time.Minute

const offerCheckTimeoutReason = "Offer checks timed out before the landing call could be parked. This is not a failure of the commit. Call land again to retry, or report an obstacle if the checks keep timing out."

// OfferCheckRequest carries the inputs needed to run declared offer checks
// against a clean committed worktree before writing landing-offer.json.
type OfferCheckRequest struct {
	CWD        string
	DurableDir string
	BaseSHA    string
	HeadSHA    string
	CallID     string

	hookDeadline time.Time // set only by the Claude PreToolUse park-and-replay path
}

// RunOfferChecks runs `tillr-gate checks --offer --scope-to-change` for a clean
// committed worktree, records fail/unknown outcomes in offer-checks.jsonl and
// landing-state.json's offer_refused, and returns *RefusalError when the offer
// should be refused inside the active session.
func RunOfferChecks(req OfferCheckRequest) error {
	if req.CWD == "" || req.BaseSHA == "" {
		return nil
	}
	head := strings.TrimSpace(req.HeadSHA)
	if head == "" {
		var err error
		head, err = headOf(req.CWD)
		if err != nil {
			return err
		}
	}
	if head == "" || head == req.BaseSHA {
		return nil
	}
	if movedBeyondBranch(req.CWD, req.BaseSHA, head) {
		return &RefusalError{fmt.Sprintf("This branch does not contain the staged base %s, which moved ahead of where the branch started. Merge or rebase onto %s, commit, and call `land` again.", req.BaseSHA, req.BaseSHA)}
	}
	if dirty, err := dirtyPaths(req.CWD); err == nil && len(dirty) > 0 {
		return &RefusalError{"Commit or remove these uncommitted paths:\n" + strings.Join(dirty, "\n")}
	}

	// Short-circuit repeated HEAD SHAs recorded in landing-state.json's offer_refused.
	statePath := ""
	if req.DurableDir != "" {
		statePath = filepath.Join(req.DurableDir, "landing-state.json")
		if state, err := readRecord(statePath); err == nil && state != nil {
			if offerRefused, ok := state["offer_refused"].([]any); ok {
				for _, rawEntry := range offerRefused {
					entry, _ := rawEntry.(map[string]any)
					if strField(entry, "commit") == head && !offerSavedRefusalIsTransient(strField(entry, "answer")) {
						msg := fmt.Sprintf("Commit %s already failed offer checks; commit a fix or report an obstacle.", head)
						if saved := strField(entry, "answer"); saved != "" {
							msg += "\n" + saved
						}
						return &RefusalError{msg}
					}
				}
			}
		}
	}

	if refusal, err := docLintRefusal(req.CWD, req.BaseSHA, head); err != nil {
		fmt.Fprintf(os.Stderr, "tillr-run doc-lint: %v; passing doc lint through\n", err)
	} else if refusal != "" {
		return &RefusalError{refusal}
	}

	// Skip cleanly when neither .tillr.toml [gate] checks_dir nor default tools/gate/checks/ exists.
	checksDir, cfgErr := settings.ReadChecksDir(req.CWD)
	if cfgErr == nil {
		_, cfgStat := os.Stat(filepath.Join(req.CWD, checksDir))
		_, defStat := os.Stat(filepath.Join(req.CWD, settings.DefaultChecksDir))
		if os.IsNotExist(cfgStat) && os.IsNotExist(defStat) {
			return nil
		}
	}

	seq := nextOfferCheckSeq(req.DurableDir)
	var logDir string
	if req.DurableDir != "" {
		logDir = filepath.Join(req.DurableDir, "offer-checks", strconv.Itoa(seq))
	} else {
		tmp, err := os.MkdirTemp("", "tillr-offer-checks-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		logDir = tmp
	}
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return err
	}

	started := time.Now().UTC()
	gateBin := resolveTillrGateBin()
	args := []string{
		"checks",
		"--offer",
		"--scope-to-change",
		"--base", req.BaseSHA,
		"--head", head,
		"--worktree", req.CWD,
		"--logs", logDir,
	}
	if err := tmpspill.CheckRoom(filepath.Dir(req.CWD)); err != nil {
		return offerInfraRefusal(err.Error())
	}
	childEnv, cleanupSpill, err := offerCheckChildEnv(filepath.Dir(req.CWD))
	if err != nil {
		return err
	}
	defer cleanupSpill()
	cmd := exec.Command(gateBin, args...)
	cmd.Dir = req.CWD
	cmd.Env = childEnv
	var stdoutBuf, stderrBuf strings.Builder
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf
	timeout := offerCheckGateTimeout
	if !req.hookDeadline.IsZero() {
		timeout = time.Until(req.hookDeadline)
		if timeout <= 0 {
			return &RefusalError{offerCheckTimeoutReason}
		}
		// A check may have its own process group and keep inherited pipes open.
		cmd.WaitDelay = 2 * time.Second
	}
	endOfferCheck := run.BeginOfferCheck(req.DurableDir)
	cmdErr := runGateProcessGroup(cmd, timeout)
	endOfferCheck()
	if !req.hookDeadline.IsZero() && errors.Is(cmdErr, context.DeadlineExceeded) {
		_ = os.WriteFile(filepath.Join(logDir, "tillr-gate.log"), []byte(cmdErr.Error()+"\n"), 0o644)
		return &RefusalError{offerCheckTimeoutReason}
	}
	wallMS := time.Since(started).Milliseconds()

	type verdictCheck struct {
		CheckID      string `json:"check_id"`
		Result       string `json:"result"`
		DurationMS   int64  `json:"duration_ms"`
		Cause        string `json:"cause,omitempty"`
		OverBudgetMS int64  `json:"over_budget_ms,omitempty"`
		LogRef       string `json:"log_ref"`
	}
	type verdictPayload struct {
		TreeSHA string         `json:"tree_sha"`
		Result  string         `json:"result"`
		Checks  []verdictCheck `json:"checks"`
	}

	var (
		parsedOK bool
		verdict  verdictPayload
		outcome  = checkresult.Unknown
		results  []checkresult.Result
	)
	if stdoutBytes := bytesTrimSpace([]byte(stdoutBuf.String())); len(stdoutBytes) > 0 {
		if env, decErr := record.Decode(stdoutBytes); decErr == nil && len(env.Payload) > 0 {
			if json.Unmarshal(env.Payload, &verdict) == nil {
				parsedOK = true
				for _, c := range verdict.Checks {
					results = append(results, checkresult.Classify(checkresult.Observation{
						Check:  c.CheckID,
						Commit: verdict.TreeSHA,
						Source: checkresult.ResultWord,
						Word:   c.Result,
					}))
				}
				agg := checkresult.Aggregate(checkresult.RunnerOrder, results)
				outcome = agg.Outcome
			}
		}
	}

	// Record per-check logs under <run-scratch>/offer-checks/<seq>/<id>.log and append offer-checks.jsonl.
	var (
		failedChecks []string
		checkEntries []map[string]any
		failingLogs  []offerCheckFailureDetail
	)
	if parsedOK {
		for i, c := range verdict.Checks {
			res := results[i]
			relLog := ""
			absLog := ""
			if c.LogRef != "" && outcome != checkresult.Pass {
				target := filepath.Join(logDir, c.CheckID+".log")
				if absSrc, err := filepath.Abs(c.LogRef); err == nil {
					if absDst, err := filepath.Abs(target); err == nil && absSrc != absDst {
						if err := copyFile(absSrc, absDst); err == nil {
							_ = os.Remove(absSrc)
						}
					}
				}
				if _, err := os.Stat(target); err == nil {
					absLog = target
					relLog = filepath.ToSlash(filepath.Join("offer-checks", strconv.Itoa(seq), c.CheckID+".log"))
				} else {
					absLog = c.LogRef
					relLog = c.LogRef
				}
			}
			entry := map[string]any{
				"id":          c.CheckID,
				"result":      string(res.Outcome),
				"duration_ms": c.DurationMS,
			}
			if c.OverBudgetMS > 0 {
				entry["over_budget_ms"] = c.OverBudgetMS
			}
			if relLog != "" {
				entry["log_path"] = relLog
			}
			checkEntries = append(checkEntries, entry)
			if res.Outcome == checkresult.Fail {
				failedChecks = append(failedChecks, c.CheckID)
				failingLogs = append(failingLogs, offerCheckFailureDetail{
					ID:           c.CheckID,
					LogPath:      absLog,
					Cause:        c.Cause,
					OverBudgetMS: c.OverBudgetMS,
				})
			}
		}
	} else {
		gateLog := filepath.Join(logDir, "tillr-gate.log")
		detail := strings.TrimSpace(stderrBuf.String())
		if cmdErr != nil {
			if detail != "" {
				detail += "\n"
			}
			detail += cmdErr.Error()
		}
		_ = os.WriteFile(gateLog, []byte(detail+"\n"), 0o644)
	}

	treeSHA := verdict.TreeSHA
	if treeSHA == "" {
		if out, err := gitRun(req.CWD, "rev-parse", "--verify", head+"^{tree}"); err == nil {
			treeSHA = strings.TrimSpace(out)
		}
	}

	if req.DurableDir != "" {
		jsonlRecord := map[string]any{
			"seq":           seq,
			"at":            started.Format(time.RFC3339Nano),
			"call_id":       req.CallID,
			"base_sha":      req.BaseSHA,
			"head_sha":      head,
			"tree_sha":      treeSHA,
			"result":        string(outcome),
			"wall_ms":       wallMS,
			"failed_checks": failedChecks,
			"checks":        checkEntries,
		}
		if err := appendOfferCheckRecord(filepath.Join(req.DurableDir, "offer-checks.jsonl"), jsonlRecord); err != nil {
			return err
		}
	}

	if outcome == checkresult.Pass {
		// A passing verdict is recorded (D-RVE1) without its logs, which are removed.
		if req.DurableDir != "" {
			_ = os.RemoveAll(logDir)
		}
		return nil
	}

	if outcome == checkresult.Fail {
		effectiveChecksDir := checksDir
		if effectiveChecksDir == "" {
			effectiveChecksDir = settings.DefaultChecksDir
		}
		refusal := formatOfferCheckRefusal(req.CWD, effectiveChecksDir, req.BaseSHA, failingLogs)
		if offerFailuresAllTransient(failingLogs) {
			// A timeout or host/budget fault says nothing about the candidate. Let
			// the drain's ordinary gate and base replay classify it instead of
			// returning the same committed HEAD to the worker until it reaches an
			// attempt or offer-refusal alert.
			fmt.Fprintf(os.Stderr, "tillr-run offer-check: %s; passing transient offer through for drain base-replay classification\n", strings.TrimSpace(refusal))
			return nil
		}
		// Any deterministic failure is a property worth returning to the
		// worker. Mixed verdicts containing a transient failure are not cached,
		// so retrying can still reproduce and isolate the deterministic part.
		if statePath != "" && !offerFailureIsTransient(failingLogs) {
			_ = recordOfferRefusal(statePath, head, req.CallID, refusal)
		}
		return &RefusalError{refusal}
	}

	// Unknown outcome: refuse in-session only if base..head edited .tillr.toml or <checks_dir>/.
	effectiveChecksDir := checksDir
	if effectiveChecksDir == "" {
		effectiveChecksDir = settings.DefaultChecksDir
	}
	if editedGateConfig(req.CWD, req.BaseSHA, head, effectiveChecksDir) {
		detail := strings.TrimSpace(stderrBuf.String())
		if detail == "" && cmdErr != nil {
			detail = cmdErr.Error()
		}
		if detail == "" && cfgErr != nil {
			detail = cfgErr.Error()
		}
		logPath := filepath.Join(logDir, "tillr-gate.log")
		if len(failingLogs) > 0 && failingLogs[0].LogPath != "" {
			logPath = failingLogs[0].LogPath
		}
		// Disk pressure in the gate's own output is an infrastructure fault: never cache it.
		if offerDiskPressurePattern.MatchString(detail) {
			return offerInfraRefusal(detail + "\nLog: " + logPath)
		}
		bounded := boundOfferCheckOutput(detail, logPath)
		refusal := fmt.Sprintf("Offer check evaluation failed because .tillr.toml or %s/ changed in %s..%s:\n%s\n\nLog: %s\nFix the configuration or check declaration and commit a new HEAD before calling `land` again.",
			effectiveChecksDir, req.BaseSHA, head, bounded, logPath)
		if statePath != "" {
			_ = recordOfferRefusal(statePath, head, req.CallID, refusal)
		}
		return &RefusalError{refusal}
	}

	// Other unknown outcomes never convict the worker's commit: log warning and pass through.
	detail := strings.TrimSpace(stderrBuf.String())
	if detail == "" && cmdErr != nil {
		detail = cmdErr.Error()
	}
	if detail == "" {
		detail = "unknown outcome"
	}
	fmt.Fprintf(os.Stderr, "tillr-run offer-check: %s; passing offer through\n", detail)
	return nil
}

type offerCheckFailureDetail struct {
	ID           string
	LogPath      string
	Cause        string
	OverBudgetMS int64
}

// offerDiskPressurePattern matches low-space output from a check: the kernel's ENOSPC text and
// the free-space gate message. Such failures reflect host /tmp pressure, not the commit.
var offerDiskPressurePattern = regexp.MustCompile(`(?i)(no space left on device|ENOSPC|free disk space .* is below)`)

// offerTimeoutCausePrefix opens the gate's cause for a check killed at its timeout_ms.
const offerTimeoutCausePrefix = "timed out after "

// offerTimeoutOutputPattern matches a timeout reported in a check's own output: the Go test panic
// for a test binary killed by -timeout, and the shard runner's no-progress stall message.
var offerTimeoutOutputPattern = regexp.MustCompile(`(?m)(^panic: test timed out after |timed out after \S+ without test progress)`)

// offerFailureIsTransient reports whether any failing check failed because of the host, not the
// commit: low-space output (ENOSPC), a timeout (in the verdict's cause or the check's output), or a
// CPU/wall budget overrun. A verdict carrying such a failure is never cached in offer_refused, even
// when it also holds a real failure, so a retry on the same tree runs the checks again.
func offerFailuresAllTransient(failures []offerCheckFailureDetail) bool {
	if len(failures) == 0 {
		return false
	}
	for _, failure := range failures {
		if !offerFailureIsTransient([]offerCheckFailureDetail{failure}) {
			return false
		}
	}
	return true
}

func offerFailureIsTransient(failures []offerCheckFailureDetail) bool {
	for _, failure := range failures {
		if strings.HasPrefix(failure.Cause, offerTimeoutCausePrefix) || failure.OverBudgetMS > 0 {
			return true
		}
		if failure.LogPath == "" {
			continue
		}
		raw, err := os.ReadFile(failure.LogPath)
		if err == nil && (offerDiskPressurePattern.Match(raw) || offerTimeoutOutputPattern.Match(raw)) {
			return true
		}
	}
	return false
}

// offerSavedRefusalIsTransient reports whether a cached refusal's saved text shows low-space,
// timeout, or budget-overrun output. Entries cached before transient failures were excluded are not
// replayed.
func offerSavedRefusalIsTransient(answer string) bool {
	return offerDiskPressurePattern.MatchString(answer) || offerTimeoutOutputPattern.MatchString(answer) ||
		offerSavedOverrunPattern.MatchString(answer)
}

// offerSavedOverrunPattern matches the cause and budget lines formatOfferCheckRefusal writes for a
// timed-out or over-budget check, and the gate's own over-budget log line.
var offerSavedOverrunPattern = regexp.MustCompile(`(?im)(^Cause: timed out after |over budget by \d+ ms|over its budget_ms)`)

// offerInfraRefusal refuses the offer in-session for an infrastructure fault. Nothing is cached in
// landing-state.json, so the same commit is checked again on the next `land` call.
func offerInfraRefusal(detail string) *RefusalError {
	return &RefusalError{fmt.Sprintf("Offer checks did not finish because the machine is out of disk space; this is an infrastructure fault, not a problem with the commit. Free space and call `land` again.\n%s", detail)}
}

func resolveTillrGateBin() string {
	if env := strings.TrimSpace(os.Getenv("TILLR_GATE_BIN")); env != "" {
		return env
	}
	if exe, err := os.Executable(); err == nil {
		base := filepath.Base(exe)
		if strings.HasPrefix(base, "tillr-run") && !strings.HasSuffix(base, ".test") {
			sibling := filepath.Join(filepath.Dir(exe), "tillr-gate")
			if info, statErr := os.Stat(sibling); statErr == nil && !info.IsDir() {
				return sibling
			}
		}
	}
	return "tillr-gate"
}

func nextOfferCheckSeq(durableDir string) int {
	if durableDir == "" {
		return 1
	}
	raw, err := os.ReadFile(filepath.Join(durableDir, "offer-checks.jsonl"))
	if err != nil {
		return 1
	}
	maxSeq := 0
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var entry struct {
			Seq int `json:"seq"`
		}
		if json.Unmarshal([]byte(line), &entry) == nil && entry.Seq > maxSeq {
			maxSeq = entry.Seq
		}
	}
	return maxSeq + 1
}

func appendOfferCheckRecord(path string, rec map[string]any) error {
	line, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err == nil {
		defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	}
	_, err = f.Write(line)
	return err
}

func recordOfferRefusal(statePath, head, callID, answer string) error {
	state, err := readRecord(statePath)
	if err != nil {
		return err
	}
	if state == nil {
		state = map[string]any{}
	}
	existing, _ := state["offer_refused"].([]any)
	for _, rawEntry := range existing {
		if entry, ok := rawEntry.(map[string]any); ok && strField(entry, "commit") == head {
			return nil
		}
	}
	existing = append(existing, map[string]any{
		"commit":  head,
		"call_id": callID,
		"answer":  answer,
	})
	state["offer_refused"] = existing
	return writeOffer(statePath, state)
}

func editedGateConfig(cwd, base, head, checksDir string) bool {
	out, err := gitRun(cwd, "diff", "--name-only", base, head)
	if err != nil {
		return false
	}
	prefix := strings.TrimSuffix(filepath.ToSlash(checksDir), "/") + "/"
	for _, line := range strings.Split(out, "\n") {
		p := strings.TrimSpace(line)
		if p == "" {
			continue
		}
		if p == ".tillr.toml" || strings.HasPrefix(p, prefix) || p == strings.TrimSuffix(prefix, "/") {
			return true
		}
	}
	return false
}

func readCheckDeclMeta(cwd, checksDir, id string) (label, command string) {
	decl, err := readRecord(filepath.Join(cwd, checksDir, id+".json"))
	if err != nil || decl == nil {
		return "", ""
	}
	label = strField(decl, "label")
	if rawCmd, ok := decl["command"].([]any); ok && len(rawCmd) > 0 {
		parts := make([]string, 0, len(rawCmd))
		for _, a := range rawCmd {
			if s, ok := a.(string); ok {
				parts = append(parts, s)
			}
		}
		command = strings.Join(parts, " ")
	}
	return label, command
}

func boundOfferCheckOutput(raw, logPath string) string {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) <= maxOfferCheckInlineBytes {
		return trimmed
	}
	const headBytes = 5000
	const tailBytes = 25000
	return trimmed[:headBytes] +
		fmt.Sprintf("\n... (truncated %d bytes; full log at %s) ...\n", len(trimmed)-(headBytes+tailBytes), logPath) +
		trimmed[len(trimmed)-tailBytes:]
}

func formatOfferCheckRefusal(cwd, checksDir, baseSHA string, failures []offerCheckFailureDetail) string {
	var b strings.Builder
	b.WriteString("Offer checks failed before landing:\n")
	var ids []string
	for _, f := range failures {
		ids = append(ids, f.ID)
		label, command := readCheckDeclMeta(cwd, checksDir, f.ID)
		fmt.Fprintf(&b, "\n### %s", f.ID)
		if label != "" && label != f.ID {
			fmt.Fprintf(&b, " (%s)", label)
		}
		b.WriteByte('\n')
		if command != "" {
			fmt.Fprintf(&b, "Command: %s\n", command)
		}
		if f.Cause != "" {
			fmt.Fprintf(&b, "Cause: %s\n", f.Cause)
		}
		if f.OverBudgetMS > 0 {
			fmt.Fprintf(&b, "Over budget by %d ms (over its budget_ms)\n", f.OverBudgetMS)
		}
		if f.LogPath != "" {
			fmt.Fprintf(&b, "Log: %s\n", f.LogPath)
			if raw, err := os.ReadFile(f.LogPath); err == nil {
				if out := boundOfferCheckOutput(string(raw), f.LogPath); out != "" {
					fmt.Fprintf(&b, "%s\n", out)
				}
			}
		}
	}
	fmt.Fprintf(&b, "\nValid moves:\n1. If this change caused the failure: fix the files, commit (or `git commit --amend`) a new HEAD, and call `land` again.\n2. If a scope=\"tree\" check is already failing on untouched base %s: report `obstacle` with kind=\"trunk\", checks=%q, base=%q (or `RESULT: blocked` with `OBSTACLE: trunk` under footer mode).",
		baseSHA, strings.Join(ids, ", "), baseSHA)
	return b.String()
}

func copyFile(src, dst string) error {
	raw, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, raw, 0o644)
}

func bytesTrimSpace(b []byte) []byte {
	return []byte(strings.TrimSpace(string(b)))
}

func headOf(cwd string) (string, error) {
	out, err := gitRun(cwd, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// movedBeyondBranch reports whether base is a commit the branch shares history
// with but does not contain: the staged base moved ahead of the branch's
// merge-base, so an offer that is not a descendant of it would be gated and
// squashed against a trunk it never took in. A base git cannot resolve, or one
// with no common history, is not judged.
func movedBeyondBranch(cwd, base, head string) bool {
	if base == "" || base == head {
		return false
	}
	if _, err := gitRun(cwd, "rev-parse", "--verify", "--quiet", base+"^{commit}"); err != nil {
		return false
	}
	mb, err := gitRun(cwd, "merge-base", base, head)
	if err != nil {
		return false
	}
	return strings.TrimSpace(mb) != base
}

func dirtyPaths(cwd string) ([]string, error) {
	seen := make(map[string]struct{})
	var paths []string
	cmds := [][]string{
		{"diff", "--name-only", "--no-renames", "-z"},
		{"diff", "--cached", "--name-only", "--no-renames", "-z"},
		{"ls-files", "--others", "--exclude-standard", "-z"},
	}
	for _, args := range cmds {
		out, err := gitRun(cwd, args...)
		if err != nil {
			return nil, err
		}
		for _, entry := range strings.Split(out, "\x00") {
			if entry == "" {
				continue
			}
			if _, ok := seen[entry]; !ok {
				seen[entry] = struct{}{}
				paths = append(paths, entry)
			}
		}
	}
	return paths, nil
}

// offerCheckEnv is the environment the gate checks run in: the worker's, minus the lane
// shim layer. The checks are the repository's own gate commands, not the worker's, so a
// whole-suite guard meant for the worker's shell must not refuse them.
func offerCheckEnv() []string {
	base := formatCheckEnv()
	if base == nil {
		base = os.Environ()
	}
	shimBin := strings.TrimRight(os.Getenv("TILLR_SHIM_BIN"), "/")
	if shimBin == "" {
		return base
	}
	out := make([]string, 0, len(base))
	for _, entry := range base {
		switch {
		case strings.HasPrefix(entry, "BASH_ENV="), strings.HasPrefix(entry, "TILLR_SEAT_BASH_ENV="):
			continue
		case strings.HasPrefix(entry, "PATH="):
			var keep []string
			for _, dir := range filepath.SplitList(strings.TrimPrefix(entry, "PATH=")) {
				if strings.TrimRight(dir, "/") != shimBin {
					keep = append(keep, dir)
				}
			}
			entry = "PATH=" + strings.Join(keep, string(os.PathListSeparator))
		}
		out = append(out, entry)
	}
	return out
}

// offerCheckChildEnv is offerCheckEnv, with GOTMPDIR (and TMPDIR when short enough) moved into
// a spill directory under parent/.tillr/tmp while /tmp is short of space. The returned cleanup
// removes that directory and must run when the checks finish.
func offerCheckChildEnv(parent string) ([]string, func(), error) {
	env := offerCheckEnv()
	dir, cleanup, err := tmpspill.Spill(parent)
	if err != nil {
		return nil, cleanup, err
	}
	if dir == "" {
		if hasEnvKey(env, "TMPDIR") {
			return env, cleanup, nil
		}
		// No usable TMPDIR was inherited (unset, or a regular file). The checks' tools would
		// fall back to /tmp, which a sandboxed lane may not write, so give them a scratch
		// directory of their own under the lane.
		laneTmp, err := os.MkdirTemp(parent, "offer-tmp-")
		if err != nil {
			cleanup()
			return nil, func() {}, fmt.Errorf("creating offer-check temp dir: %w", err)
		}
		out := make([]string, 0, len(env)+1)
		for _, entry := range env {
			if !strings.HasPrefix(entry, "TMPDIR=") {
				out = append(out, entry)
			}
		}
		return append(out, "TMPDIR="+laneTmp), func() {
			cleanup()
			_ = os.RemoveAll(laneTmp)
		}, nil
	}
	return tmpspill.Env(env, dir), cleanup, nil
}

func hasEnvKey(env []string, key string) bool {
	for _, entry := range env {
		if strings.HasPrefix(entry, key+"=") {
			return true
		}
	}
	return false
}

func formatCheckEnv() []string {
	tmpdir := os.Getenv("TMPDIR")
	if tmpdir == "" {
		return nil
	}
	if err := os.MkdirAll(tmpdir, 0o700); err == nil {
		if info, err := os.Stat(tmpdir); err == nil && info.IsDir() {
			return nil
		}
	}
	env := os.Environ()
	out := make([]string, 0, len(env))
	for _, entry := range env {
		if !strings.HasPrefix(entry, "TMPDIR=") {
			out = append(out, entry)
		}
	}
	return out
}

// ValidateObstacle validates obstacle tool arguments and returns the canonical
// {"kind": ..., "fields": ...} map, or *RefusalError when invalid.
func ValidateObstacle(args map[string]any) (map[string]any, error) {
	return validateObstacle(args)
}

// ValidateNoChange validates no_change tool arguments and returns the canonical
// {"cause": ..., "evidence": ..., "why_no_change": ...} map, or *RefusalError.
func ValidateNoChange(args map[string]any) (map[string]string, error) {
	return validateNoChange(args)
}

// WriteLandingOffer atomically writes offer as JSON to path (mode 0600).
func WriteLandingOffer(path string, offer map[string]any) error {
	if err := writeOffer(path, offer); err != nil {
		return err
	}
	if strField(offer, "tool") == "surface_work" {
		if err := recordSurfaceWorkCall(filepath.Dir(path), strField(offer, "call_id")); err != nil {
			return err
		}
	}
	return nil
}

// RecordOpenLandingState updates landing-state.json in durable so the newly
// parked offer appears in "open" while preserving any existing "open" and
// "refused" entries.
func RecordOpenLandingState(durable string, offer map[string]any) error {
	if durable == "" || offer == nil {
		return nil
	}
	path := filepath.Join(durable, "landing-state.json")
	state, err := readRecord(path)
	if err != nil {
		return err
	}
	if state == nil {
		state = map[string]any{}
	}
	callID := strField(offer, "call_id")
	openList, _ := state["open"].([]any)
	for _, rawEntry := range openList {
		if entry, ok := rawEntry.(map[string]any); ok && strField(entry, "call_id") == callID {
			return nil
		}
	}
	tool := strField(offer, "tool")
	if tool == "" {
		tool = "land"
	}
	entry := map[string]any{
		"call_id": callID,
		"tool":    tool,
		"base":    strField(offer, "base"),
	}
	if commit := strField(offer, "commit"); commit != "" {
		entry["commit"] = commit
	}
	openList = append(openList, entry)
	state["open"] = openList
	if _, ok := state["refused"]; !ok {
		state["refused"] = []any{}
	}
	return writeOffer(path, state)
}

// EndingOfferRequest carries the inputs needed to validate and build a
// landing-offer.json record for land, obstacle, no_change, or surface_work.
type EndingOfferRequest struct {
	Tool            string // "land", "obstacle", "no_change", or "surface_work"
	LandLabel       string // display name for land in error messages (default "land")
	RebaseToolLabel string // display name for rebase_trunk in error messages (default "rebase_trunk")
	CallID          string
	CWD             string
	Transcript      string
	DurableDir      string
	BaseSHA         string
	BriefPath       string
	AllowNoChange   bool
	Input           map[string]any
	Answered        func(callID string) bool
	Answer          map[string]any

	hookDeadline time.Time
}

// deliveredAsMessage says the adapter delivered the staged answer as the session's next
// message, not as the deferred call's result (run-claude writes the marker).
func deliveredAsMessage(durable string) bool {
	raw, err := os.ReadFile(filepath.Join(durable, "landing-delivery"))
	return err == nil && strings.TrimSpace(string(raw)) == "message"
}

// BuildEndingOffer validates a land, obstacle, or no_change call against the
// worktree and landing-state.json, returning the offer map to write, (nil, nil)
// when callID is already open in landing-state.json, or *RefusalError for a
// local mistake the model can fix in-turn.
func BuildEndingOffer(req EndingOfferRequest) (map[string]any, error) {
	landLabel := req.LandLabel
	if landLabel == "" {
		landLabel = "land"
	}
	isAnswered := req.Answered
	if isAnswered == nil {
		isAnswered = func(string) bool { return false }
	}
	if req.Tool == "no_change" && !req.AllowNoChange {
		return nil, &RefusalError{"no_change is not allowed on this stage."}
	}
	state, err := readRecord(filepath.Join(req.DurableDir, "landing-state.json"))
	if err != nil {
		return nil, err
	}
	if state == nil {
		state = map[string]any{}
	}
	openList, _ := state["open"].([]any)
	answerDelivered := req.Answer != nil && (isAnswered(strField(req.Answer, "call_id")) || deliveredAsMessage(req.DurableDir))
	for _, rawEntry := range openList {
		entry, _ := rawEntry.(map[string]any)
		entryID := strField(entry, "call_id")
		// The call the staged answer names has its answer this turn, as a tool result or, when
		// the replay was refused, as a message; the transcript holds a result only for the first.
		delivered := answerDelivered && strField(req.Answer, "call_id") == entryID
		if entryID != "" && entryID != req.CallID && !delivered && !isAnswered(entryID) {
			return nil, &RefusalError{fmt.Sprintf("Another ending call is open: %s.", entryID)}
		}
	}
	for _, rawEntry := range openList {
		entry, _ := rawEntry.(map[string]any)
		if strField(entry, "call_id") == req.CallID {
			return nil, nil // already open; defer without rewriting offer
		}
	}
	if req.Answer != nil && !answerDelivered {
		return nil, &RefusalError{"The staged landing answer belongs to a different call."}
	}

	toolInput := req.Input
	if toolInput == nil {
		toolInput = map[string]any{}
	}
	briefPath := req.BriefPath
	if briefPath == "" {
		briefPath = os.Getenv("BOARD_DRAIN_BRIEF")
	}
	curTitle := currentItemTitle(briefPath)

	effectiveBase := run.ResolveEffectiveNodeBase(req.DurableDir, req.BaseSHA)

	if req.Tool == "surface_work" {
		calls, err := readSurfaceWorkCalls(req.DurableDir)
		if err != nil {
			return nil, err
		}
		if len(calls) >= MaxOutsideWorkPerCall && !slices.Contains(calls, req.CallID) {
			return nil, &RefusalError{fmt.Sprintf("surface_work may be called at most %d times per run.", MaxOutsideWorkPerCall)}
		}
		parsed, err := ValidateOutsideWorkEntry(toolInput, "surface_work", true, curTitle)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"call_id":      req.CallID,
			"tool":         "surface_work",
			"base":         effectiveBase,
			"surface_work": parsed,
			"transcript":   req.Transcript,
		}, nil
	}

	refusedList, _ := state["refused"].([]any)

	switch req.Tool {
	case "land":
		head, err := headOf(req.CWD)
		if err != nil {
			return nil, err
		}
		if head == effectiveBase {
			// When the node base was pinned at HEAD (e.g. after a restage or between-node
			// rebase) while the item's own base (item_base_sha) is still behind HEAD,
			// item_base_sha..HEAD is the commit range to offer; any prior refusal on
			// HEAD is still enforced below.
			if itemBase := laneItemBase(req.DurableDir, req.CWD); itemBase != "" && itemBase != head && isAncestorOf(req.CWD, itemBase, head) {
				effectiveBase = itemBase
			}
		}
		if head == effectiveBase {
			// The node base was pinned at a commit made after the staged base, with no
			// rebase onto HEAD recorded: the staged base..HEAD is the commit range to offer.
			if staged := postStageBase(req.DurableDir, req.CWD, req.BaseSHA, head); staged != "" {
				effectiveBase = staged
			}
		}
		if head == effectiveBase {
			baseLabel := "staged base"
			if effectiveBase != req.BaseSHA {
				baseLabel = "current base"
			}
			return nil, &RefusalError{fmt.Sprintf("There is no commit to offer: HEAD is still the %s.", baseLabel)}
		}
		dirty, err := dirtyPaths(req.CWD)
		if err != nil {
			return nil, err
		}
		if len(dirty) > 0 {
			return nil, &RefusalError{"Commit or remove these uncommitted paths:\n" + strings.Join(dirty, "\n")}
		}
		if movedBeyondBranch(req.CWD, effectiveBase, head) {
			return nil, &RefusalError{fmt.Sprintf("This branch does not contain the staged base %s, which moved ahead of where the branch started. Merge or rebase onto %s, commit, and call `%s` again.", effectiveBase, effectiveBase, landLabel)}
		}
		for _, rawEntry := range refusedList {
			entry, _ := rawEntry.(map[string]any)
			if strField(entry, "commit") == head {
				if ro, ok := entry["report_only"].(bool); ok && ro {
					continue
				}
				return nil, &RefusalError{fmt.Sprintf("This commit was already refused. A new commit is required.\n%s", strField(entry, "answer"))}
			}
		}
		if err := RunOfferChecks(OfferCheckRequest{
			CWD:          req.CWD,
			DurableDir:   req.DurableDir,
			BaseSHA:      effectiveBase,
			HeadSHA:      head,
			CallID:       req.CallID,
			hookDeadline: req.hookDeadline,
		}); err != nil {
			return nil, err
		}
		requestWords, filedRequest := briefSavedRequestWords(briefPath)
		leftUndone, err := validateLeftUndone(toolInput["left_undone"], requestWords, filedRequest)
		if err != nil {
			return nil, err
		}
		outsideWork, err := validateOutsideWorkList(toolInput["outside_work"], curTitle)
		if err != nil {
			return nil, err
		}
		flakeClaims, err := validateFlakeClaimsList(toolInput["flake_claims"])
		if err != nil {
			return nil, err
		}
		workingMethods, err := validateWorkingMethods(toolInput["working_methods"])
		if err != nil {
			return nil, err
		}
		offer := map[string]any{
			"call_id":    req.CallID,
			"tool":       "land",
			"commit":     head,
			"base":       effectiveBase,
			"transcript": req.Transcript,
		}
		if len(leftUndone) > 0 {
			offer["left_undone"] = leftUndone
		}
		if len(outsideWork) > 0 {
			offer["outside_work"] = outsideWork
		}
		if len(flakeClaims) > 0 {
			offer["flake_claims"] = flakeClaims
		}
		if len(workingMethods) > 0 {
			offer["working_methods"] = workingMethods
		}
		return offer, nil

	case "no_change":
		head, err := headOf(req.CWD)
		if err != nil {
			return nil, err
		}
		parsed, err := validateNoChange(toolInput)
		if err != nil {
			return nil, err
		}
		outsideWork, err := validateOutsideWorkList(toolInput["outside_work"], curTitle)
		if err != nil {
			return nil, err
		}
		workingMethods, err := validateWorkingMethods(toolInput["working_methods"])
		if err != nil {
			return nil, err
		}
		if head != effectiveBase {
			baseLabel := "staged base"
			if effectiveBase != req.BaseSHA {
				baseLabel = "current base"
			}
			return nil, &RefusalError{fmt.Sprintf("A commit exists at HEAD (HEAD is not the %s); call `%s` instead.", baseLabel, landLabel)}
		}
		dirty, err := dirtyPaths(req.CWD)
		if err != nil {
			return nil, err
		}
		if len(dirty) > 0 {
			return nil, &RefusalError{
				fmt.Sprintf("The worktree is not clean; commit and call `%s`, or remove uncommitted paths before calling no_change:\n", landLabel) +
					strings.Join(dirty, "\n"),
			}
		}
		for _, rawEntry := range refusedList {
			entry, _ := rawEntry.(map[string]any)
			if strField(entry, "tool") != "no_change" || strField(entry, "base") != effectiveBase {
				continue
			}
			finding, ok := entry["finding"].(map[string]any)
			if !ok {
				continue
			}
			if strings.TrimSpace(strField(finding, "cause")) == parsed["cause"] &&
				strings.TrimSpace(strField(finding, "evidence")) == parsed["evidence"] &&
				strings.TrimSpace(strField(finding, "why_no_change")) == parsed["why_no_change"] {
				return nil, &RefusalError{
					fmt.Sprintf("This no_change finding was already refused. Provide new evidence or make the required change.\n%s", strField(entry, "answer")),
				}
			}
		}
		offer := map[string]any{
			"call_id":    req.CallID,
			"tool":       "no_change",
			"base":       effectiveBase,
			"finding":    parsed,
			"transcript": req.Transcript,
		}
		if len(outsideWork) > 0 {
			offer["outside_work"] = outsideWork
		}
		if len(workingMethods) > 0 {
			offer["working_methods"] = workingMethods
		}
		return offer, nil

	default: // "obstacle"
		parsed, err := validateObstacle(toolInput)
		if err != nil {
			return nil, err
		}
		if parsed["kind"] == "trunk" {
			fields, _ := parsed["fields"].(map[string]string)
			checks := fields["CHECKS"]
			rebaseLabel := req.RebaseToolLabel
			if rebaseLabel == "" {
				rebaseLabel = "rebase_trunk"
			}
			if guard := run.CheckObstacleTrunkGuard(req.DurableDir, req.CWD, req.BaseSHA, checks, rebaseLabel); guard != "" {
				return nil, &RefusalError{guard}
			}
		}
		if parsed["kind"] == "seat" {
			if head, err := headOf(req.CWD); err == nil && head == effectiveBase {
				dirty, err := dirtyPaths(req.CWD)
				if err != nil {
					return nil, err
				}
				if len(dirty) == 0 {
					return nil, &RefusalError{"A seat obstacle needs an attempt: make a change or commit first, then report what you tried."}
				}
			}
		}
		return map[string]any{
			"call_id":    req.CallID,
			"tool":       "obstacle",
			"base":       effectiveBase,
			"obstacle":   parsed,
			"transcript": req.Transcript,
		}, nil
	}
}

func validateObstacle(args map[string]any) (map[string]any, error) {
	rawKind := args["kind"]
	kindStr, _ := rawKind.(string)
	kind := strings.ToLower(strings.TrimSpace(kindStr))
	required, ok := obstacleRequired[kind]
	if !ok {
		if rawKind == nil {
			rawKind = ""
		}
		encoded, _ := json.Marshal(rawKind)
		kinds := make([]string, 0, len(obstacleRequired))
		for k := range obstacleRequired {
			kinds = append(kinds, k)
		}
		sort.Strings(kinds)
		return nil, &refusalError{fmt.Sprintf("Invalid obstacle kind %s; expected one of %s.", string(encoded), strings.Join(kinds, ", "))}
	}
	fields := make(map[string]string, len(required))
	var missing []string
	for _, name := range required {
		lower := strings.ToLower(name)
		raw, _ := args[lower].(string)
		val := strings.TrimSpace(raw)
		if val != "" {
			fields[name] = val
		} else {
			missing = append(missing, lower)
		}
	}
	for _, name := range ObstacleOptional[kind] {
		if val := strings.TrimSpace(strField(args, strings.ToLower(name))); val != "" {
			fields[name] = val
		}
	}
	if len(missing) > 0 {
		return nil, &refusalError{fmt.Sprintf("The %s obstacle is missing required field(s): %s.", kind, strings.Join(missing, ", "))}
	}
	if kind == "tooling" {
		if problem := run.ToolingObstacleCommandProblem(fields["COMMAND"]); problem != "" {
			return nil, &refusalError{problem}
		}
		rawPaths := strings.ReplaceAll(fields["PATHS"], ",", " ")
		var entries []string
		for _, tok := range strings.Fields(rawPaths) {
			p := strings.Trim(tok, "`*-")
			if p != "" {
				entries = append(entries, p)
			}
		}
		if len(entries) == 0 {
			return nil, &refusalError{fmt.Sprintf("The %s obstacle is missing required field(s): paths.", kind)}
		}
		for _, p := range entries {
			if strings.HasPrefix(p, "/") || p == ".." || strings.HasPrefix(p, "../") {
				return nil, &refusalError{fmt.Sprintf("The %s obstacle's paths must be repository-relative, and %s is not.", kind, p)}
			}
		}
	}
	return map[string]any{"kind": kind, "fields": fields}, nil
}

// briefSavedRequestWords returns the saved request words of a filed request's brief and whether
// the brief is one. A brief without the section is not a filed request.
func briefSavedRequestWords(briefPath string) ([]byte, bool) {
	if briefPath == "" {
		briefPath = os.Getenv("BOARD_DRAIN_BRIEF")
	}
	if briefPath == "" {
		return nil, false
	}
	raw, err := os.ReadFile(briefPath)
	if err != nil {
		return nil, false
	}
	loc := savedRequestWordsRe.FindIndex(raw)
	if loc == nil {
		return nil, false
	}
	return raw[loc[1]:], true
}

// validateLeftUndone checks a land call's left_undone list. Only a filed request may carry it,
// and each quote must appear byte for byte in the saved request words; both refusals name the
// fix so the worker can retry in the same session.
func validateLeftUndone(raw any, requestWords []byte, filedRequest bool) ([]map[string]any, error) {
	if raw == nil {
		return nil, nil
	}
	if !filedRequest {
		return nil, &RefusalError{"left_undone is only supported on filed requests; this item is not one, so land without left_undone."}
	}
	arr, ok := raw.([]any)
	if !ok {
		return nil, &RefusalError{"left_undone must be an array."}
	}
	validReasons := map[string]bool{
		"other-seat":              true,
		"tree-does-not-establish": true,
		"tree-contradicts":        true,
		"ruling-forbids":          true,
	}
	out := make([]map[string]any, 0, len(arr))
	for i, item := range arr {
		m, ok := item.(map[string]any)
		if !ok || m == nil {
			return nil, &RefusalError{fmt.Sprintf("left_undone[%d] must be an object.", i)}
		}
		quote, _ := m["quote"].(string)
		cid := strings.TrimSpace(strField(m, "criterion_id"))
		if quote == "" && cid == "" {
			return nil, &RefusalError{fmt.Sprintf("left_undone[%d] must provide a non-empty quote or criterion_id.", i)}
		}
		reason := strings.TrimSpace(strField(m, "reason"))
		if !validReasons[reason] {
			return nil, &RefusalError{fmt.Sprintf("left_undone[%d].reason %q must be one of: other-seat, tree-does-not-establish, tree-contradicts, ruling-forbids.", i, reason)}
		}
		evidence := strings.TrimSpace(strField(m, "evidence"))
		if evidence == "" {
			return nil, &RefusalError{fmt.Sprintf("left_undone[%d].evidence must be non-empty.", i)}
		}
		entry := map[string]any{"reason": reason, "evidence": evidence}
		if quote != "" {
			if !bytes.Contains(requestWords, []byte(quote)) {
				return nil, &RefusalError{leftUndoneQuoteRefusal(quote, requestWords)}
			}
			entry["quote"] = quote
		}
		if cid != "" {
			entry["criterion_id"] = cid
		}
		out = append(out, entry)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// NormalizeOutsideWorkTitle trims, strips backticks, lowercases, and collapses
// internal whitespace runs to a single space.
func NormalizeOutsideWorkTitle(s string) string {
	s = strings.ReplaceAll(s, "`", "")
	s = strings.ToLower(s)
	return strings.Join(strings.Fields(s), " ")
}

func currentItemTitle(briefPath string) string {
	if envTitle := strings.TrimSpace(os.Getenv("TILLR_ITEM_TITLE")); envTitle != "" {
		return envTitle
	}
	if briefPath == "" {
		return ""
	}
	raw, err := os.ReadFile(briefPath)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "# ") {
			if _, title, ok := strings.Cut(trimmed[2:], " — "); ok {
				return strings.TrimSpace(title)
			}
		}
		break
	}
	return ""
}

func readSurfaceWorkCalls(durable string) ([]string, error) {
	if durable == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(filepath.Join(durable, surfaceWorkCallsFile))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var calls []string
	if err := json.Unmarshal(raw, &calls); err != nil {
		return nil, err
	}
	return calls, nil
}

func recordSurfaceWorkCall(durable, callID string) error {
	if durable == "" || callID == "" {
		return nil
	}
	calls, err := readSurfaceWorkCalls(durable)
	if err != nil {
		return err
	}
	if slices.Contains(calls, callID) {
		return nil
	}
	calls = append(calls, callID)
	encoded, err := json.Marshal(calls)
	if err != nil {
		return err
	}
	target := filepath.Join(durable, surfaceWorkCallsFile)
	temp := target + ".tmp." + randomHex16()
	if err := os.WriteFile(temp, append(encoded, '\n'), 0600); err != nil {
		return err
	}
	return os.Rename(temp, target)
}

func ValidateOutsideWorkEntry(args map[string]any, prefix string, requireMode bool, currentTitle string) (map[string]any, error) {
	if args == nil {
		return nil, &RefusalError{fmt.Sprintf("%s must be an object.", prefix)}
	}
	title := strings.TrimSpace(strField(args, "title"))
	if len(title) == 0 || len(title) > MaxOutsideWorkTitleBytes {
		return nil, &RefusalError{fmt.Sprintf("%s.title must be 1..%d UTF-8 bytes.", prefix, MaxOutsideWorkTitleBytes)}
	}
	if strings.ContainsAny(title, "\r\n") {
		return nil, &RefusalError{fmt.Sprintf("%s.title must be a single line.", prefix)}
	}
	if strings.Contains(title, "{{") {
		return nil, &RefusalError{fmt.Sprintf("%s.title must not contain `{{`.", prefix)}
	}
	if currentTitle != "" && NormalizeOutsideWorkTitle(title) == NormalizeOutsideWorkTitle(currentTitle) {
		return nil, &RefusalError{fmt.Sprintf("%s.title must not match the current item's own title.", prefix)}
	}

	words, _ := args["words"].(string)
	if strings.TrimSpace(words) == "" || len(words) > MaxOutsideWorkWordsBytes {
		return nil, &RefusalError{fmt.Sprintf("%s.words must be non-empty and at most %d UTF-8 bytes.", prefix, MaxOutsideWorkWordsBytes)}
	}

	causeKey := strings.TrimSpace(strField(args, "cause_key"))
	if causeKey != "" {
		if len(causeKey) > MaxOutsideWorkCauseKeyBytes {
			return nil, &RefusalError{fmt.Sprintf("%s.cause_key must be at most %d bytes.", prefix, MaxOutsideWorkCauseKeyBytes)}
		}
		for i := 0; i < len(causeKey); i++ {
			b := causeKey[i]
			if b < 0x21 || b > 0x7e {
				return nil, &RefusalError{fmt.Sprintf("%s.cause_key must contain only ASCII graphic characters.", prefix)}
			}
		}
	}

	var cleanPaths []string
	if rawPaths, hasPaths := args["paths"]; hasPaths && rawPaths != nil {
		arr, ok := rawPaths.([]any)
		if !ok {
			if strs, okStr := rawPaths.([]string); okStr {
				for _, s := range strs {
					arr = append(arr, s)
				}
			} else {
				return nil, &RefusalError{fmt.Sprintf("%s.paths must be an array of strings.", prefix)}
			}
		}
		if len(arr) > MaxOutsideWorkPaths {
			return nil, &RefusalError{fmt.Sprintf("%s.paths may have at most %d entries.", prefix, MaxOutsideWorkPaths)}
		}
		for j, rawP := range arr {
			s, ok := rawP.(string)
			if !ok {
				return nil, &RefusalError{fmt.Sprintf("%s.paths[%d] must be a string.", prefix, j)}
			}
			p := filepath.ToSlash(strings.TrimSpace(s))
			if p == "" || strings.HasPrefix(p, "/") {
				return nil, &RefusalError{fmt.Sprintf("%s.paths[%d] %q must be repo-relative.", prefix, j, s)}
			}
			cleaned := path.Clean(p)
			if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.Contains(cleaned, "/../") {
				return nil, &RefusalError{fmt.Sprintf("%s.paths[%d] %q must not escape the repository.", prefix, j, s)}
			}
			cleanPaths = append(cleanPaths, cleaned)
		}
	}

	var cleanCriteria []string
	if rawCriteria, hasCriteria := args["criteria"]; hasCriteria && rawCriteria != nil {
		arr, ok := rawCriteria.([]any)
		if !ok {
			if strs, okStr := rawCriteria.([]string); okStr {
				for _, s := range strs {
					arr = append(arr, s)
				}
			} else {
				return nil, &RefusalError{fmt.Sprintf("%s.criteria must be an array of strings.", prefix)}
			}
		}
		if len(arr) > MaxOutsideWorkCriteria {
			return nil, &RefusalError{fmt.Sprintf("%s.criteria may have at most %d entries.", prefix, MaxOutsideWorkCriteria)}
		}
		for j, rawC := range arr {
			s, ok := rawC.(string)
			if !ok {
				return nil, &RefusalError{fmt.Sprintf("%s.criteria[%d] must be a string.", prefix, j)}
			}
			c := strings.TrimSpace(s)
			if len(c) == 0 || len(c) > MaxOutsideWorkCriterionBytes {
				return nil, &RefusalError{fmt.Sprintf("%s.criteria[%d] must be 1..%d UTF-8 bytes.", prefix, j, MaxOutsideWorkCriterionBytes)}
			}
			if strings.ContainsAny(c, "\r\n") {
				return nil, &RefusalError{fmt.Sprintf("%s.criteria[%d] must be a single line.", prefix, j)}
			}
			if strings.Contains(c, "{{") {
				return nil, &RefusalError{fmt.Sprintf("%s.criteria[%d] must not contain `{{`.", prefix, j)}
			}
			cleanCriteria = append(cleanCriteria, c)
		}
	}

	seat := strings.TrimSpace(strField(args, "seat"))
	if seat == "" {
		seat = "build"
	}
	if seat != "build" && seat != "design" {
		return nil, &RefusalError{fmt.Sprintf("%s.seat %q must be \"build\" or \"design\".", prefix, seat)}
	}

	out := map[string]any{
		"title": title,
		"words": words,
		"seat":  seat,
	}
	if causeKey != "" {
		out["cause_key"] = causeKey
	}
	if len(cleanPaths) > 0 {
		out["paths"] = cleanPaths
	}
	if len(cleanCriteria) > 0 {
		out["criteria"] = cleanCriteria
	}

	if requireMode {
		mode := strings.TrimSpace(strField(args, "mode"))
		if mode != "continue" && mode != "block" {
			return nil, &RefusalError{fmt.Sprintf("%s.mode %q must be \"continue\" or \"block\".", prefix, mode)}
		}
		out["mode"] = mode
		if mode == "block" {
			reason := strings.TrimSpace(strField(args, "block_reason"))
			if reason == "" {
				reason = title
			}
			if strings.ContainsAny(reason, "\r\n") {
				return nil, &RefusalError{fmt.Sprintf("%s.block_reason must be a single line.", prefix)}
			}
			if len(reason) > MaxOutsideWorkBlockReasonBytes {
				return nil, &RefusalError{fmt.Sprintf("%s.block_reason must be at most %d UTF-8 bytes.", prefix, MaxOutsideWorkBlockReasonBytes)}
			}
			out["block_reason"] = reason
		}
	}
	return out, nil
}

func validateOutsideWorkList(raw any, currentTitle string) ([]map[string]any, error) {
	if raw == nil {
		return nil, nil
	}
	arr, ok := raw.([]any)
	if !ok {
		return nil, &RefusalError{"outside_work must be an array."}
	}
	if len(arr) > MaxOutsideWorkPerCall {
		return nil, &RefusalError{fmt.Sprintf("outside_work may have at most %d entries.", MaxOutsideWorkPerCall)}
	}
	out := make([]map[string]any, 0, len(arr))
	for i, item := range arr {
		m, ok := item.(map[string]any)
		if !ok || m == nil {
			return nil, &RefusalError{fmt.Sprintf("outside_work[%d] must be an object.", i)}
		}
		entry, err := ValidateOutsideWorkEntry(m, fmt.Sprintf("outside_work[%d]", i), false, currentTitle)
		if err != nil {
			return nil, err
		}
		out = append(out, entry)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func validateFlakeClaimsList(raw any) ([]map[string]any, error) {
	if raw == nil {
		return nil, nil
	}
	arr, ok := raw.([]any)
	if !ok {
		return nil, &RefusalError{"flake_claims must be an array."}
	}
	if len(arr) > 3 {
		return nil, &RefusalError{"flake_claims may have at most 3 entries per run."}
	}
	out := make([]map[string]any, 0, len(arr))
	for i, item := range arr {
		m, ok := item.(map[string]any)
		if !ok || m == nil {
			return nil, &RefusalError{fmt.Sprintf("flake_claims[%d] must be an object.", i)}
		}
		sel := strings.TrimSpace(strField(m, "selector"))
		ev := strings.TrimSpace(strField(m, "evidence"))
		if sel == "" {
			return nil, &RefusalError{fmt.Sprintf("flake_claims[%d].selector must be non-empty.", i)}
		}
		if ev == "" {
			return nil, &RefusalError{fmt.Sprintf("flake_claims[%d].evidence must be non-empty.", i)}
		}
		entry := map[string]any{
			"selector": sel,
			"evidence": ev,
		}
		if output := strings.TrimSpace(strField(m, "output")); output != "" {
			entry["output"] = output
		}
		out = append(out, entry)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func validateNoChange(args map[string]any) (map[string]string, error) {
	cause := strings.TrimSpace(strField(args, "cause"))
	evidence := strings.TrimSpace(strField(args, "evidence"))
	why := strings.TrimSpace(strField(args, "why_no_change"))
	var missing []string
	if cause == "" {
		missing = append(missing, "cause")
	}
	if evidence == "" {
		missing = append(missing, "evidence")
	}
	if why == "" {
		missing = append(missing, "why_no_change")
	}
	if len(missing) > 0 {
		return nil, &refusalError{fmt.Sprintf("no_change is missing required field(s): %s.", strings.Join(missing, ", "))}
	}
	return map[string]string{"cause": cause, "evidence": evidence, "why_no_change": why}, nil
}

func randomHex16() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func writeOffer(path string, offer map[string]any) error {
	raw, err := json.Marshal(offer)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	temp := fmt.Sprintf("%s.%s", path, randomHex16())
	f, err := os.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer func() {
		_ = os.Remove(temp)
	}()
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(temp, path)
}

// isEndingToolName reports whether a tool name is one of the four ending tools.
func isEndingToolName(name string) bool {
	return name == landTool || name == obstacleTool || name == noChangeTool || name == surfaceWorkTool
}

func preToolUse(event map[string]any, durable, base string, allowNoChange bool) (string, string, error) {
	name := strField(event, "tool_name")
	callID := strField(event, "tool_use_id")
	var hookDeadline time.Time
	if name == landTool {
		hookDeadline = time.Now().Add(min(preToolUseOfferCheckTimeout, offerCheckGateTimeout))
	}
	cwd := strField(event, "cwd")
	if cwd == "" {
		var err error
		cwd, err = os.Getwd()
		if err != nil {
			return "", "", err
		}
	}
	transcript := strField(event, "transcript_path")
	ending := isEndingToolName(name)
	if ending {
		// The server never sees the transcript; this record is how it learns where the call
		// sits if the harness runs the call without a deferral. A failed write is not a
		// reason to refuse the call.
		seen := map[string]any{
			"call_id": callID, "transcript": transcript, "session_id": strField(event, "session_id"),
		}
		if !hookDeadline.IsZero() {
			seen["offer_check_deadline"] = hookDeadline.Format(time.RFC3339Nano)
		}
		_ = writeOffer(filepath.Join(durable, seenFile), seen)
	}

	answer, err := readRecord(filepath.Join(durable, "landing-answer.json"))
	if err != nil {
		return "", "", err
	}
	if ending && answer != nil && strField(answer, "call_id") == callID {
		return "allow", "delivering the gate's answer as this call's result", nil
	}

	offerPath := filepath.Join(durable, "landing-offer.json")
	offer, err := readRecord(offerPath)
	if err != nil {
		return "", "", err
	}
	if offer != nil {
		offered := strField(offer, "call_id")
		if ending && offered == callID {
			return "defer", "", nil // replay of a call already parked
		}
		isAnswered, err := answered(transcript, offered)
		if err != nil {
			return "", "", err
		}
		if isAnswered {
			_ = os.Remove(offerPath) // a call that has its result never parked
		} else {
			return "deny", fmt.Sprintf("Another ending call is open: %s. Make no other tool call; this session is ending.", offered), nil
		}
	}
	if !ending {
		return "allow", "", nil
	}

	record, err := buildEndingOffer(event, name, callID, cwd, transcript, durable, base, allowNoChange, answer, hookDeadline)
	if err != nil {
		var ref *refusalError
		if errors.As(err, &ref) {
			return "deny", ref.msg, nil
		}
		return "", "", err
	}
	if record == nil {
		// Already open in landing-state.json for this call_id.
		return "defer", "", nil
	}
	if err := WriteLandingOffer(offerPath, record); err != nil {
		return "", "", err
	}
	return "defer", "", nil
}

func buildEndingOffer(
	event map[string]any,
	name, callID, cwd, transcript, durable, base string,
	allowNoChange bool,
	answer map[string]any,
	hookDeadline time.Time,
) (map[string]any, error) {
	tool := "obstacle"
	switch name {
	case landTool:
		tool = "land"
	case noChangeTool:
		tool = "no_change"
	case surfaceWorkTool:
		tool = "surface_work"
	}
	toolInput, _ := event["tool_input"].(map[string]any)
	return BuildEndingOffer(EndingOfferRequest{
		Tool:            tool,
		LandLabel:       landTool,
		RebaseToolLabel: rebaseTrunkTool,
		CallID:          callID,
		CWD:             cwd,
		Transcript:      transcript,
		DurableDir:      durable,
		BaseSHA:         base,
		AllowNoChange:   allowNoChange,
		Input:           toolInput,
		Answered: func(id string) bool {
			ok, _ := answered(transcript, id)
			return ok
		},
		Answer:       answer,
		hookDeadline: hookDeadline,
	})
}

func readBriefBeforeSavedWordsPath(brief string) (string, bool) {
	if brief == "" {
		return "", false
	}
	raw, err := os.ReadFile(brief)
	if err != nil {
		return "", false
	}
	text := string(raw)
	if loc := savedWordsRe.FindStringIndex(text); loc != nil {
		text = text[:loc[0]]
	}
	return text, true
}

func readBriefBeforeSavedWords() (string, bool) {
	return readBriefBeforeSavedWordsPath(os.Getenv("BOARD_DRAIN_BRIEF"))
}

// AllowsUnchangedPiece reports whether briefPath authorizes finishing an
// unchanged write piece at its clean base with RESULT: done.
func AllowsUnchangedPiece(briefPath string) bool {
	text, ok := readBriefBeforeSavedWordsPath(briefPath)
	if !ok {
		return false
	}
	return unchangedRe.MatchString(text)
}

// AllowsReplyOnly reports whether briefPath authorizes a comment run to finish
// with RESULT: done after writing its replies file and no commit.
func AllowsReplyOnly(briefPath string) bool {
	text, ok := readBriefBeforeSavedWordsPath(briefPath)
	if !ok {
		return false
	}
	return replyOnlyRe.MatchString(text)
}

// AllowsNoChange reports whether briefPath authorizes a no_change ending.
func AllowsNoChange(briefPath string) bool {
	text, ok := readBriefBeforeSavedWordsPath(briefPath)
	if !ok {
		return false
	}
	if body, ok := markdownSectionBody(text, "Workflow node"); ok {
		if nodeNoChgRe.MatchString(body) {
			return true
		}
	}
	if body, ok := markdownSectionBody(text, "Finishing", "No-change ending"); ok {
		return plainNoChgRe.MatchString(body)
	}
	return false
}

func markdownSectionBody(text string, headings ...string) (string, bool) {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		matched := false
		for _, h := range headings {
			if line == "## "+h {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		end := len(lines)
		for j := i + 1; j < len(lines); j++ {
			if strings.HasPrefix(lines[j], "## ") {
				end = j
				break
			}
		}
		return strings.Join(lines[i+1:end], "\n"), true
	}
	return "", false
}

func allowsUnchangedPiece() bool {
	return AllowsUnchangedPiece(os.Getenv("BOARD_DRAIN_BRIEF"))
}

func allowsNoChange() bool {
	return AllowsNoChange(os.Getenv("BOARD_DRAIN_BRIEF"))
}

func stopHook(event map[string]any, durable, base string, allowNoChange bool) (string, error) {
	if pause := os.Getenv("TILLR_PAUSE_REQUEST"); pause != "" {
		if _, err := os.Stat(pause); err == nil {
			return "", nil
		}
	}
	cwd := strField(event, "cwd")
	if cwd == "" {
		var err error
		cwd, err = os.Getwd()
		if err != nil {
			return "", err
		}
	}
	if _, err := os.Stat(filepath.Join(durable, "landing-offer.json")); err == nil {
		return "", nil
	}
	text := ""
	if transcript := strField(event, "transcript_path"); transcript != "" {
		rows, err := readTranscriptRows(transcript, 0)
		if err != nil {
			return "", err
		}
		for _, row := range rows {
			if strField(row, "type") == "assistant" {
				var sb strings.Builder
				for _, b := range blocks(row) {
					if strField(b, "type") == "text" {
						sb.WriteString(strField(b, "text"))
					}
				}
				if sb.Len() > 0 {
					text = sb.String()
				}
			}
		}
	}
	allowUnchanged := allowsUnchangedPiece()
	head, err := headOf(cwd)
	if err != nil {
		return "", fmt.Errorf("git rev-parse HEAD failed: %w", err)
	}
	status, err := gitRun(cwd, "status", "--porcelain=v1", "--untracked-files=all")
	if err != nil {
		return "", fmt.Errorf("git status failed: %w", err)
	}
	trimmedText := strings.TrimRightFunc(text, unicode.IsSpace)
	lastLine := trimmedText
	if idx := strings.LastIndex(trimmedText, "\n"); idx >= 0 {
		lastLine = trimmedText[idx+1:]
	}
	effectiveBase := run.ResolveEffectiveNodeBase(durable, base)
	if allowUnchanged && head == effectiveBase && status == "" && strings.TrimSpace(lastLine) == "RESULT: done" {
		return "", nil
	}
	diff, err := gitRun(cwd, "diff", "HEAD")
	if err != nil {
		return "", fmt.Errorf("git diff HEAD failed: %w", err)
	}
	state := strings.Join([]string{head, status, diff}, "\x00")
	mark := filepath.Join(durable, "stop-nudge")
	sum := sha256.Sum256([]byte(state + "\x00" + text))
	fingerprint := hex.EncodeToString(sum[:])
	if prev, err := os.ReadFile(mark); err == nil {
		if strings.TrimSpace(string(prev)) == fingerprint {
			return "", nil
		}
	}
	if effectiveBase != "" && head != effectiveBase && status == "" && strings.TrimSpace(lastLine) == "RESULT: done" {
		if err := RunOfferChecks(OfferCheckRequest{
			CWD:        cwd,
			DurableDir: durable,
			BaseSHA:    effectiveBase,
			HeadSHA:    head,
		}); err != nil {
			var ref *refusalError
			if errors.As(err, &ref) {
				if writeErr := os.WriteFile(mark, []byte(fingerprint+"\n"), 0644); writeErr != nil {
					return "", writeErr
				}
				return ref.msg, nil
			}
			return "", err
		}
	}
	if err := os.WriteFile(mark, []byte(fingerprint+"\n"), 0644); err != nil {
		return "", err
	}
	var reason string
	if allowNoChange {
		reason = "You ended without calling `mcp__tillr__land`, `mcp__tillr__obstacle`, or `mcp__tillr__no_change`. " +
			"Call land when your commit is ready, no_change when reproductions show nothing in the repository needs changing, " +
			"or obstacle when an obstacle holds."
	} else {
		reason = "You ended without calling `mcp__tillr__land` or `mcp__tillr__obstacle`. Call land " +
			"when your commit is ready, or obstacle when an obstacle holds."
	}
	if allowUnchanged {
		reason += " If the piece already holds at its unchanged, clean base, end with RESULT: done instead."
	}
	return reason, nil
}

// Held reports whether a session transcript holds a deferred call:
// 0 when held, 3 when already resolved, 1 otherwise.
func Held(transcript, callID string) int {
	if callID == "" {
		return 1
	}
	rows, err := readTranscriptRows(transcript, tailWindow)
	if err != nil {
		return 1
	}
	deferred, resolved := false, false
	for _, row := range rows {
		if att, ok := row["attachment"].(map[string]any); ok {
			if strField(att, "type") == "hook_deferred_tool" && strField(att, "toolUseID") == callID {
				deferred, resolved = true, false
			}
		}
		for _, b := range blocks(row) {
			if strField(b, "type") == "tool_result" && strField(b, "tool_use_id") == callID {
				resolved = true
			}
		}
	}
	if resolved {
		return 3
	}
	if deferred {
		return 0
	}
	return 1
}

func shQuote(s string) string {
	if s == "" {
		return "''"
	}
	if shSafeRe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

func loadSettingsSpec(spec string) (map[string]any, error) {
	stripped := strings.TrimSpace(spec)
	var raw []byte
	if strings.HasPrefix(stripped, "{") {
		raw = []byte(stripped)
	} else {
		var err error
		raw, err = os.ReadFile(spec)
		if err != nil {
			return nil, err
		}
	}
	var body any
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, err
	}
	obj, ok := body.(map[string]any)
	if !ok {
		return nil, errors.New("settings must be a JSON object")
	}
	return obj, nil
}

func mergeSettings(target, incoming map[string]any) {
	for key, value := range incoming {
		if key == "hooks" {
			incHooks, incOK := value.(map[string]any)
			tgtHooks, tgtOK := target["hooks"].(map[string]any)
			if incOK && tgtOK {
				for eventName, entries := range incHooks {
					if list, ok := entries.([]any); ok {
						existing, _ := tgtHooks[eventName].([]any)
						tgtHooks[eventName] = append(existing, list...)
					} else {
						tgtHooks[eventName] = entries
					}
				}
				continue
			}
		}
		incMap, incOK := value.(map[string]any)
		tgtMap, tgtOK := target[key].(map[string]any)
		if incOK && tgtOK {
			mergeSettings(tgtMap, incMap)
			continue
		}
		target[key] = value
	}
}

func prepare(durable, base, baseSettings, extraSettingsFile string, blocking bool) (map[string]string, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	exe, err = filepath.Abs(exe)
	if err != nil {
		return nil, err
	}
	launch := func(words ...string) string {
		parts := make([]string, 0, len(words)+2)
		parts = append(parts, shQuote(exe), shQuote("claude-landing"))
		for _, w := range words {
			parts = append(parts, shQuote(w))
		}
		return strings.Join(parts, " ")
	}
	var extra []string
	if allowsNoChange() {
		extra = append(extra, "--allow-no-change")
	}
	if blocking {
		extra = append(extra, "--blocking")
	}
	args := append([]string{"--durable", durable, "--base", base}, extra...)
	mcpArgs := append([]string{"claude-landing", "mcp", "--durable", durable}, extra...)
	if blocking && base != "" {
		// The blocking server settles the landing against the goal base itself, so it needs it too.
		mcpArgs = append(mcpArgs, "--base", base)
	}
	mcp := map[string]any{
		"mcpServers": map[string]any{
			serverName: map[string]any{
				"type":    "stdio",
				"command": exe,
				"args":    mcpArgs,
			},
		},
	}
	settings := map[string]any{}
	if baseSettings != "" {
		spec, err := loadSettingsSpec(baseSettings)
		if err != nil {
			return nil, err
		}
		mergeSettings(settings, spec)
	}
	if extraSettingsFile != "" {
		raw, err := os.ReadFile(extraSettingsFile)
		if err != nil {
			return nil, err
		}
		for _, part := range strings.Split(string(raw), "\x00") {
			if part == "" {
				continue
			}
			spec, err := loadSettingsSpec(part)
			if err != nil {
				return nil, err
			}
			mergeSettings(settings, spec)
		}
	}
	hooks, ok := settings["hooks"].(map[string]any)
	if !ok {
		hooks = map[string]any{}
		settings["hooks"] = hooks
	}
	preList, _ := hooks["PreToolUse"].([]any)
	hooks["PreToolUse"] = append(preList, map[string]any{
		"matcher": "*",
		"hooks": []any{
			map[string]any{
				"type":    "command",
				"command": launch(append([]string{"pre-tool-use"}, args...)...),
			},
		},
	})
	postList, _ := hooks["PostToolUse"].([]any)
	hooks["PostToolUse"] = append(postList, map[string]any{
		"matcher": "*",
		"hooks": []any{
			map[string]any{
				"type":    "command",
				"command": launch(append([]string{"post-tool-use"}, args...)...),
			},
		},
	})
	stopList, _ := hooks["Stop"].([]any)
	hooks["Stop"] = append(stopList, map[string]any{
		"hooks": []any{
			map[string]any{
				"type":    "command",
				"command": launch(append([]string{"stop"}, args...)...),
			},
		},
	})
	paths := make(map[string]string, 2)
	for _, item := range []struct {
		name string
		body any
	}{
		{"claude-mcp.json", mcp},
		{"claude-settings.json", settings},
	} {
		outPath := filepath.Join(durable, item.name)
		paths[item.name] = outPath
		encoded, err := json.Marshal(item.body)
		if err != nil {
			return nil, err
		}
		encoded = append(encoded, '\n')
		if err := os.WriteFile(outPath, encoded, 0644); err != nil {
			return nil, err
		}
	}
	return paths, nil
}

func validateWorkingMethods(raw any) ([]run.WorkingMethodEntry, error) {
	entries, err := run.ValidateWorkingMethodsAny(raw)
	if err != nil {
		return nil, &RefusalError{err.Error()}
	}
	return entries, nil
}

// leftUndoneQuoteRefusal names a quote that is not found byte for byte in the saved request
// words, carrying the words so the worker can copy a quote exactly or name a criterion_id.
func leftUndoneQuoteRefusal(quote string, requestWords []byte) string {
	return fmt.Sprintf(
		"Your LEFT-UNDONE quote %q is not found byte for byte in the saved request words below. "+
			"Copy each quote exactly from these words, or name a filer criterion_id instead.\n\nSaved request words:\n%s",
		quote, requestWords,
	)
}

// mcpTools lists the ending tools. left_undone is advertised only on a filed request.
func mcpTools(allowNoChange, filedRequest bool) []map[string]any {
	kinds := make([]string, 0, len(obstacleRequired))
	for k := range obstacleRequired {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)

	obsProps := map[string]any{
		"kind": map[string]any{"type": "string", "enum": kinds},
	}
	for _, f := range obstacleFields {
		obsProps[f] = map[string]any{"type": "string"}
	}

	outsideWorkSchema := map[string]any{
		"type":        "array",
		"description": "Optional list of outside-work defects discovered while working (surface-and-continue).",
		"items": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"title":     map[string]any{"type": "string"},
				"words":     map[string]any{"type": "string"},
				"cause_key": map[string]any{"type": "string"},
				"paths":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"criteria":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"seat":      map[string]any{"type": "string", "enum": []string{"build", "design"}},
			},
			"required":             []string{"title", "words"},
			"additionalProperties": false,
		},
	}

	workingMethodsSchema := map[string]any{
		"type":        "array",
		"description": "Optional list of up to 3 reusable working methods discovered during this run (repository terms only; no item or run IDs).",
		"items": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"method_key":  map[string]any{"type": "string"},
				"summary":     map[string]any{"type": "string"},
				"commands":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"paths":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"symptom":     map[string]any{"type": "string"},
				"recipe":      map[string]any{"type": "string"},
				"retire_when": map[string]any{"type": "string"},
			},
			"required":             []string{"method_key", "summary", "commands", "recipe", "retire_when"},
			"additionalProperties": false,
		},
	}

	items := []map[string]any{
		{
			"name":        "land",
			"description": "Offer the commit at HEAD for landing, ending this run.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"left_undone": map[string]any{
						"type":        "array",
						"description": "Optional list of sentences or criteria left undone due to a request flaw, with reason and evidence.",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"quote":        map[string]any{"type": "string"},
								"criterion_id": map[string]any{"type": "string"},
								"reason":       map[string]any{"type": "string", "enum": []string{"other-seat", "tree-does-not-establish", "tree-contradicts", "ruling-forbids"}},
								"evidence":     map[string]any{"type": "string"},
							},
							"required":             []string{"reason", "evidence"},
							"additionalProperties": false,
						},
					},
					"outside_work":    outsideWorkSchema,
					"working_methods": workingMethodsSchema,
					"flake_claims": map[string]any{
						"type":        "array",
						"description": "Optional list of failing tests judged unrelated to this change, with evidence for flake quarantine.",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"selector": map[string]any{"type": "string"},
								"evidence": map[string]any{"type": "string"},
								"output":   map[string]any{"type": "string"},
							},
							"required":             []string{"selector", "evidence"},
							"additionalProperties": false,
						},
					},
				},
				"additionalProperties": false,
			},
		},
		{
			"name":        "obstacle",
			"description": "Report an obstacle that prevents finishing this run, ending the run until resolved. Provide kind and that kind's required fields.",
			"inputSchema": map[string]any{
				"type":                 "object",
				"required":             []string{"kind"},
				"properties":           obsProps,
				"additionalProperties": false,
			},
		},
		{
			"name":        "surface_work",
			"description": "Surface broken work outside this item mid-run: mode \"continue\" files/attaches and resumes in-turn; mode \"block\" preserves progress and parks on the prerequisite.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"mode", "title", "words"},
				"properties": map[string]any{
					"mode":         map[string]any{"type": "string", "enum": []string{"continue", "block"}},
					"block_reason": map[string]any{"type": "string"},
					"title":        map[string]any{"type": "string"},
					"words":        map[string]any{"type": "string"},
					"cause_key":    map[string]any{"type": "string"},
					"paths":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"criteria":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"seat":         map[string]any{"type": "string", "enum": []string{"build", "design"}},
				},
				"additionalProperties": false,
			},
		},
	}
	if allowNoChange {
		items = append(items, map[string]any{
			"name":        "no_change",
			"description": "Report a reproduced finding that nothing in the repository needs changing, ending this run.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"cause", "evidence", "why_no_change"},
				"properties": map[string]any{
					"cause":           map[string]any{"type": "string"},
					"evidence":        map[string]any{"type": "string"},
					"why_no_change":   map[string]any{"type": "string"},
					"outside_work":    outsideWorkSchema,
					"working_methods": workingMethodsSchema,
				},
				"additionalProperties": false,
			},
		})
	}
	items = append(items, map[string]any{
		"name":        "rebase_trunk",
		"description": "Rebase the lane worktree onto the authorized target commit in <lane>/trunk-green.json or <lane>/trunk-overlap.json and advance the recorded base via tillr-run lane-rebase.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"reconcile": map[string]any{
					"type":        "boolean",
					"description": "Advance base to target_sha and materialize conflict markers onto target_sha if the rebase conflicts.",
				},
			},
			"additionalProperties": false,
		},
	})
	if !filedRequest {
		landProperties := items[0]["inputSchema"].(map[string]any)["properties"].(map[string]any)
		delete(landProperties, "left_undone")
	}
	return items
}

// filedRequestFromEnv reports whether the staged brief is a filed request's.
func filedRequestFromEnv() bool {
	_, ok := briefSavedRequestWords("")
	return ok
}

const (
	seenFile  = "landing-seen.json"
	faultFile = "adapter-fault.json"
)

// toolUseSiblings returns the ids of every tool_use in the assistant message that holds
// callID, and whether that message was found in the transcript.
func toolUseSiblings(transcript, callID string) ([]string, bool) {
	rows, err := readTranscriptRows(transcript, 0)
	if err != nil {
		return nil, false
	}
	msgID := ""
	found := false
	for _, row := range rows {
		for _, b := range blocks(row) {
			if strField(b, "type") == "tool_use" && strField(b, "id") == callID {
				found = true
				if msg, ok := row["message"].(map[string]any); ok {
					msgID = strField(msg, "id")
				}
			}
		}
	}
	if !found {
		return nil, false
	}
	var ids []string
	for _, row := range rows {
		msg, _ := row["message"].(map[string]any)
		own := false
		for _, b := range blocks(row) {
			if strField(b, "type") == "tool_use" && (strField(b, "id") == callID || (msgID != "" && strField(msg, "id") == msgID)) {
				own = true
			}
		}
		if !own {
			continue
		}
		for _, b := range blocks(row) {
			if strField(b, "type") == "tool_use" {
				ids = append(ids, strField(b, "id"))
			}
		}
	}
	return ids, true
}

// seenCall finds the transcript and session of an ending call: the hook's record when it
// ran, otherwise the session's own transcript under the harness's config directory.
func seenCall(durable, callID string) (transcript, session string) {
	if seen, _ := readRecord(filepath.Join(durable, seenFile)); seen != nil && strField(seen, "call_id") == callID {
		transcript, session = strField(seen, "transcript"), strField(seen, "session_id")
	}
	if session == "" && transcript != "" {
		session = strings.TrimSuffix(filepath.Base(transcript), ".jsonl")
	}
	if transcript == "" {
		session = os.Getenv("BOARD_DRAIN_SESSION")
		cfg := os.Getenv("CLAUDE_CONFIG_DIR")
		if cfg == "" {
			if home, err := os.UserHomeDir(); err == nil {
				cfg = filepath.Join(home, ".claude")
			}
		}
		if session != "" && cfg != "" {
			if hits, _ := filepath.Glob(filepath.Join(cfg, "projects", "*", session+".jsonl")); len(hits) > 0 {
				transcript = hits[0]
			}
		}
	}
	return transcript, session
}

// recordNotParkedFault writes the adapter-fault record for a call that was alone in its
// message and ran without being parked, and says whether it did. The record is written
// once; a repeated call finds it and gets the same answer. A call sent with others, or one
// whose message cannot be read, is not a fault.
func recordNotParkedFault(durable, callID string) bool {
	if callID == "" {
		return false
	}
	path := filepath.Join(durable, faultFile)
	if existing, _ := readRecord(path); existing != nil {
		return true
	}
	transcript, session := seenCall(durable, callID)
	if transcript == "" {
		return false
	}
	return writeFaultIfAlone(durable, "not-parked", "", callID, transcript, session)
}

// writeFaultIfAlone writes the adapter-fault record when the call was alone in its
// assistant message, and says whether it did.
func writeFaultIfAlone(durable, kind, detail, callID, transcript, session string) bool {
	ids, ok := toolUseSiblings(transcript, callID)
	if !ok || len(ids) != 1 {
		return false
	}
	runID := os.Getenv("BOARD_DRAIN_RUN")
	if runID == "" {
		runID = os.Getenv("TILLR_RUN_ID")
	}
	record := map[string]any{
		"kind": kind, "call_id": callID, "session_id": session, "run_id": runID,
		"transcript": transcript, "at": time.Now().UTC().Format(time.RFC3339),
	}
	if detail != "" {
		record["detail"] = detail
	}
	return writeOffer(filepath.Join(durable, faultFile), record) == nil
}

func executeRebaseTrunkMCP(params map[string]any, durable, base string) map[string]any {
	cwd, err := os.Getwd()
	if err != nil {
		return map[string]any{
			"content": []any{map[string]any{"type": "text", "text": err.Error()}},
			"isError": true,
		}
	}
	bin := strings.TrimSpace(os.Getenv("TILLR_RUN_BIN"))
	if bin == "" {
		if exe, exeErr := os.Executable(); exeErr == nil && exe != "" {
			bin = exe
		} else {
			bin = "tillr-run"
		}
	}
	cmdArgs := []string{"lane-rebase", "--json", "--worktree", cwd, "--durable-dir", durable}
	if strings.TrimSpace(base) != "" {
		cmdArgs = append(cmdArgs, "--base", base)
	}
	if laneDir := run.ResolveLaneDir(durable, cwd); laneDir != "" {
		cmdArgs = append(cmdArgs, "--lane-dir", laneDir)
	}
	arguments, _ := params["arguments"].(map[string]any)
	if reconcile, _ := arguments["reconcile"].(bool); reconcile {
		cmdArgs = append(cmdArgs, "--reconcile")
	}
	cmd := exec.Command(bin, cmdArgs...)
	cmd.Dir = cwd
	var stdoutBuf, stderrBuf strings.Builder
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf
	runErr := cmd.Run()
	outText := strings.TrimSpace(stdoutBuf.String())
	errText := strings.TrimSpace(stderrBuf.String())
	text := outText
	if outText != "" {
		var parsed map[string]any
		if json.Unmarshal([]byte(outText), &parsed) == nil {
			if msg, ok := parsed["message"].(string); ok && strings.TrimSpace(msg) != "" {
				text = strings.TrimSpace(msg)
			}
		}
	}
	if text == "" {
		text = errText
	}
	if text == "" && runErr != nil {
		text = runErr.Error()
	}
	if text == "" {
		text = "Rebased onto trunk target."
	}
	return map[string]any{
		"content": []any{map[string]any{"type": "text", "text": text}},
		"isError": runErr != nil,
	}
}

func callTool(params map[string]any, durable string) map[string]any {
	if name := strField(params, "name"); name == "rebase_trunk" || name == rebaseTrunkTool {
		return executeRebaseTrunkMCP(params, durable, os.Getenv("TILLR_GOAL_BASE"))
	}
	meta, _ := params["_meta"].(map[string]any)
	callID := strField(meta, "claudecode/toolUseId")
	answer, err := readRecord(filepath.Join(durable, "landing-answer.json"))
	if err == nil && answer != nil && callID != "" && strField(answer, "call_id") == callID {
		if text, ok := answer["text"].(string); ok && strings.TrimSpace(text) != "" {
			return map[string]any{
				"content": []any{map[string]any{"type": "text", "text": text}},
				"isError": strField(answer, "kind") != "surfaced",
			}
		}
	}
	// The harness ran the call without a deferral, or without an answer: nothing was offered.
	offerPath := filepath.Join(durable, "landing-offer.json")
	if offer, err := readRecord(offerPath); err == nil && offer != nil {
		if callID == "" || strField(offer, "call_id") == callID {
			_ = os.Remove(offerPath)
		}
	}
	// Claude may proceed without a verdict after killing PreToolUse. The same
	// call's expired deadline is enough to withhold a backend fault, even if the
	// harness has not written its timeout telemetry to the transcript.
	if seen, _ := readRecord(filepath.Join(durable, seenFile)); callID != "" && strField(seen, "call_id") == callID {
		deadline, err := time.Parse(time.RFC3339Nano, strField(seen, "offer_check_deadline"))
		if err == nil && !time.Now().Before(deadline) {
			return map[string]any{
				"content": []any{map[string]any{"type": "text", "text": offerCheckTimeoutReason}},
				"isError": true,
			}
		}
	}
	if fault := recordNotParkedFault(durable, callID); fault {
		return map[string]any{
			"content": []any{map[string]any{
				"type": "text",
				"text": "The adapter faulted: this ending call was not parked, and it was not your mistake. This run is ending and the operator has been told. Make no further tool calls.",
			}},
			"isError": true,
		}
	}
	return map[string]any{
		"content": []any{map[string]any{
			"type": "text",
			"text": "This call was not parked. Call mcp__tillr__land or mcp__tillr__obstacle by itself, with no other tool call in the same message.",
		}},
		"isError": true,
	}
}

// mcpServerOptions configures serveMCPWith. Blocking selects call-blocks: the four ending
// tools write landing-offer.json and hold the tools/call until the drain answers or settles
// that call_id. The zero value is the non-blocking server.
type mcpServerOptions struct {
	durable       string
	base          string
	allowNoChange bool
	blocking      bool
	// ending, when set, serves the node-ending tools (verdict or finish_node) in place of
	// the landing tools.
	ending *nodeEndingContract
}

func serveMCP(durable string, allowNoChange bool, stdin io.Reader, stdout io.Writer) error {
	return serveMCPWith(context.Background(), mcpServerOptions{durable: durable, allowNoChange: allowNoChange}, stdin, stdout)
}

func serveMCPWith(ctx context.Context, opts mcpServerOptions, stdin io.Reader, stdout io.Writer) error {
	durable, allowNoChange := opts.durable, opts.allowNoChange
	r := bufio.NewReader(stdin)
	for {
		line, err := r.ReadBytes('\n')
		if trimmed := strings.TrimSpace(string(line)); trimmed != "" {
			var message map[string]any
			if uErr := json.Unmarshal([]byte(trimmed), &message); uErr != nil {
				return fmt.Errorf("malformed JSON-RPC line: %w", uErr)
			}
			if message == nil {
				return errors.New("malformed JSON-RPC line: expected object")
			}
			ident, hasID := message["id"]
			if hasID && ident != nil {
				method := strField(message, "method")
				var reply map[string]any
				switch method {
				case "initialize":
					params, _ := message["params"].(map[string]any)
					proto := strField(params, "protocolVersion")
					if proto == "" {
						proto = "2024-11-05"
					}
					reply = map[string]any{
						"jsonrpc": "2.0",
						"id":      ident,
						"result": map[string]any{
							"protocolVersion": proto,
							"capabilities":    map[string]any{"tools": map[string]any{}},
							"serverInfo":      map[string]any{"name": serverName, "version": "1"},
							"instructions":    instructions,
						},
					}
				case "tools/list":
					tools := mcpTools(allowNoChange, filedRequestFromEnv())
					if opts.ending != nil {
						tools = nodeEndingMCPTools(opts.ending)
					}
					reply = map[string]any{
						"jsonrpc": "2.0",
						"id":      ident,
						"result":  map[string]any{"tools": tools},
					}
				case "tools/call":
					params, _ := message["params"].(map[string]any)
					if params == nil {
						params = map[string]any{}
					}
					if opts.ending != nil {
						reply = map[string]any{
							"jsonrpc": "2.0",
							"id":      ident,
							"result":  callNodeEndingTool(params, durable, opts.ending),
						}
						break
					}
					if opts.blocking && blockingEndingToolName(strField(params, "name")) != "" {
						result, err := callBlockingEndingTool(ctx, params, opts)
						if err != nil {
							return err
						}
						reply = map[string]any{"jsonrpc": "2.0", "id": ident, "result": result}
						break
					}
					reply = map[string]any{
						"jsonrpc": "2.0",
						"id":      ident,
						"result":  callTool(params, durable),
					}
				case "ping":
					reply = map[string]any{
						"jsonrpc": "2.0",
						"id":      ident,
						"result":  map[string]any{},
					}
				default:
					reply = map[string]any{
						"jsonrpc": "2.0",
						"id":      ident,
						"error":   map[string]any{"code": -32601, "message": "method not found"},
					}
				}
				if encoded, err := json.Marshal(reply); err == nil {
					_, _ = stdout.Write(append(encoded, '\n'))
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

type landingOptions struct {
	command           string
	rest              []string
	durable           string
	base              string
	settingsJSON      string
	extraSettingsFile string
	allowNoChange     bool
	blocking          bool
	ending            bool
}

func parseLandingArgs(argv []string) (landingOptions, error) {
	opts := landingOptions{
		durable: os.Getenv("YOLO_DURABLE_DIR"),
		base:    os.Getenv("TILLR_GOAL_BASE"),
	}
	var positionals []string
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		switch {
		case arg == "--allow-no-change":
			opts.allowNoChange = true
		case arg == "--blocking":
			opts.blocking = true
		case arg == "--ending":
			opts.ending = true
		case arg == "--durable":
			if i+1 >= len(argv) {
				return opts, errors.New("--durable needs a value")
			}
			i++
			opts.durable = argv[i]
		case strings.HasPrefix(arg, "--durable="):
			opts.durable = strings.TrimPrefix(arg, "--durable=")
		case arg == "--base":
			if i+1 >= len(argv) {
				return opts, errors.New("--base needs a value")
			}
			i++
			opts.base = argv[i]
		case strings.HasPrefix(arg, "--base="):
			opts.base = strings.TrimPrefix(arg, "--base=")
		case arg == "--settings-json":
			if i+1 >= len(argv) {
				return opts, errors.New("--settings-json needs a value")
			}
			i++
			opts.settingsJSON = argv[i]
		case strings.HasPrefix(arg, "--settings-json="):
			opts.settingsJSON = strings.TrimPrefix(arg, "--settings-json=")
		case arg == "--extra-settings-file":
			if i+1 >= len(argv) {
				return opts, errors.New("--extra-settings-file needs a value")
			}
			i++
			opts.extraSettingsFile = argv[i]
		case strings.HasPrefix(arg, "--extra-settings-file="):
			opts.extraSettingsFile = strings.TrimPrefix(arg, "--extra-settings-file=")
		case arg == "--":
			positionals = append(positionals, argv[i+1:]...)
			i = len(argv)
		case strings.HasPrefix(arg, "-"):
			return opts, fmt.Errorf("unknown argument %q", arg)
		default:
			positionals = append(positionals, arg)
		}
	}
	if len(positionals) == 0 {
		return opts, errors.New("a subcommand is required: mcp, pre-tool-use, post-tool-use, stop, held, prepare, answer")
	}
	opts.command = positionals[0]
	opts.rest = positionals[1:]
	switch opts.command {
	case "mcp", "pre-tool-use", "post-tool-use", "stop", "held", "prepare", "answer", "ending-stop", "ending-prepare", "merge-settings":
		return opts, nil
	default:
		return opts, fmt.Errorf("invalid choice %q (choose from mcp, pre-tool-use, post-tool-use, stop, held, prepare, answer, ending-stop, ending-prepare, merge-settings)", opts.command)
	}
}

// RunLanding is the CLI entry point for `tillr-run claude-landing`.
func RunLanding(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) > 0 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprintln(stdout, "usage: tillr-run claude-landing {mcp,pre-tool-use,post-tool-use,stop,held,prepare,answer,ending-stop,ending-prepare,merge-settings} [options]")
		return 0
	}
	opts, err := parseLandingArgs(args)
	if err != nil {
		fmt.Fprintf(stderr, "landing: %v\n", err)
		return 2
	}
	if opts.command == "held" {
		if len(opts.rest) < 2 {
			return 1
		}
		return Held(opts.rest[0], opts.rest[1])
	}
	if opts.command == "answer" {
		if len(opts.rest) < 3 {
			return 1
		}
		raw, err := os.ReadFile(opts.rest[0])
		if err != nil {
			return 1
		}
		var ans map[string]any
		if err := json.Unmarshal(raw, &ans); err != nil {
			return 1
		}
		call, callOK := ans["call_id"].(string)
		text, textOK := ans["text"].(string)
		if !callOK || call == "" || !textOK || text == "" {
			return 1
		}
		if err := os.WriteFile(opts.rest[1], []byte(call), 0644); err != nil {
			return 1
		}
		if err := os.WriteFile(opts.rest[2], []byte(text), 0644); err != nil {
			return 1
		}
		return 0
	}
	if opts.command == "merge-settings" {
		settings := map[string]any{}
		for _, spec := range opts.rest {
			incoming, err := loadSettingsSpec(spec)
			if err != nil {
				fmt.Fprintf(stderr, "landing: invalid settings: %v\n", err)
				return 2
			}
			mergeSettings(settings, incoming)
		}
		encoded, err := json.Marshal(settings)
		if err != nil {
			fmt.Fprintf(stderr, "landing: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, string(encoded))
		return 0
	}
	if opts.durable == "" {
		fmt.Fprintln(stderr, "landing: the run's scratch directory is not staged")
		return 2
	}
	switch opts.command {
	case "ending-prepare":
		settingsPath, err := prepareNodeEnding(opts.durable)
		if err != nil {
			fmt.Fprintf(stderr, "landing: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, settingsPath)
		return 0
	case "ending-stop":
		reason, err := nodeEndingStopReason(opts.durable)
		if err != nil {
			fmt.Fprintf(stderr, "landing: %v\n", err)
			return 1
		}
		if reason != "" {
			encoded, err := json.Marshal(map[string]any{"decision": "block", "reason": reason})
			if err != nil {
				fmt.Fprintf(stderr, "landing: %v\n", err)
				return 1
			}
			fmt.Fprintln(stdout, string(encoded))
		}
		return 0
	case "mcp":
		mcpOpts := mcpServerOptions{durable: opts.durable, base: opts.base, allowNoChange: opts.allowNoChange, blocking: opts.blocking}
		if opts.ending {
			contract, err := readNodeEndingContract()
			if err != nil || contract == nil {
				fmt.Fprintf(stderr, "landing: --ending needs a non-land %s: %v\n", nodeEndingContractEnv, err)
				return 2
			}
			mcpOpts.ending = contract
		}
		if err := serveMCPWith(context.Background(), mcpOpts, stdin, stdout); err != nil {
			fmt.Fprintf(stderr, "landing: %v\n", err)
			return 1
		}
		return 0
	case "prepare":
		paths, err := prepare(opts.durable, opts.base, opts.settingsJSON, opts.extraSettingsFile, opts.blocking)
		if err != nil {
			fmt.Fprintf(stderr, "landing: invalid settings: %v\n", err)
			return 2
		}
		encoded, err := json.Marshal(paths)
		if err != nil {
			fmt.Fprintf(stderr, "landing: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, string(encoded))
		return 0
	case "pre-tool-use":
		var event map[string]any
		if err := json.NewDecoder(stdin).Decode(&event); err != nil {
			fmt.Fprintf(stderr, "landing: %v\n", err)
			return 1
		}
		if opts.blocking {
			// call-blocks: the MCP server publishes the offer and holds the ending call itself, so
			// the hook passes ending calls through without a second offer or a deferral. Other
			// tools are denied only while a blocking offer is open; the hook never answers it.
			name := strField(event, "tool_name")
			if isEndingToolName(name) || !IsBlockingCallPending(opts.durable) {
				return 0
			}
			out := map[string]any{
				"hookEventName":            "PreToolUse",
				"permissionDecision":       "deny",
				"permissionDecisionReason": "a landing call is waiting for its answer; this tool runs after it settles",
			}
			encoded, err := json.Marshal(map[string]any{"hookSpecificOutput": out})
			if err != nil {
				fmt.Fprintf(stderr, "landing: %v\n", err)
				return 1
			}
			fmt.Fprintln(stdout, string(encoded))
			return 0
		}
		decision, reason, err := preToolUse(event, opts.durable, opts.base, opts.allowNoChange)
		if err != nil {
			// Exit 1 is a non-blocking hook error: the harness would run the call unparked
			// and the server would answer "not parked" to every repeat. Exit 2 blocks it.
			name := strField(event, "tool_name")
			if name != landTool && name != obstacleTool && name != noChangeTool && name != surfaceWorkTool {
				fmt.Fprintf(stderr, "landing: %v\n", err)
				return 1 // another tool's call is not this hook's to block
			}
			_ = writeFaultIfAlone(opts.durable, "hook-error", err.Error(), strField(event, "tool_use_id"),
				strField(event, "transcript_path"), strField(event, "session_id"))
			fmt.Fprintf(stderr, "landing: the adapter's hook failed, and this call is blocked: %v\n", err)
			return 2
		}
		if decision == "allow" && reason == "" {
			return 0 // not an ending call: no opinion
		}
		out := map[string]any{
			"hookEventName":      "PreToolUse",
			"permissionDecision": decision,
		}
		if reason != "" {
			out["permissionDecisionReason"] = reason
		}
		encoded, err := json.Marshal(map[string]any{"hookSpecificOutput": out})
		if err != nil {
			fmt.Fprintf(stderr, "landing: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, string(encoded))
		return 0
	case "post-tool-use":
		var event map[string]any
		if err := json.NewDecoder(stdin).Decode(&event); err != nil {
			fmt.Fprintf(stderr, "landing: %v\n", err)
			return 1
		}
		cwd := strField(event, "cwd")
		if cwd == "" {
			cwd, _ = os.Getwd()
		}
		greenNotice, err := run.CheckTurnGapTrunkGreen(opts.durable, cwd, opts.base, rebaseTrunkTool)
		if err != nil {
			fmt.Fprintf(stderr, "landing: %v\n", err)
			return 1
		}
		overlapNotice, err := run.CheckTurnGapTrunkOverlap(opts.durable, cwd, opts.base, rebaseTrunkTool)
		if err != nil {
			fmt.Fprintf(stderr, "landing: %v\n", err)
			return 1
		}
		var parts []string
		if greenNotice != "" {
			parts = append(parts, greenNotice)
		}
		if overlapNotice != "" {
			parts = append(parts, overlapNotice)
		}
		notice := strings.Join(parts, "\n\n")
		if notice == "" {
			return 0
		}
		encoded, err := json.Marshal(map[string]any{
			"hookSpecificOutput": map[string]any{
				"hookEventName":     "PostToolUse",
				"additionalContext": notice,
			},
		})
		if err != nil {
			fmt.Fprintf(stderr, "landing: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, string(encoded))
		return 0
	default: // stop
		var event map[string]any
		if err := json.NewDecoder(stdin).Decode(&event); err != nil {
			fmt.Fprintf(stderr, "landing: %v\n", err)
			return 1
		}
		reason, err := stopHook(event, opts.durable, opts.base, opts.allowNoChange)
		if err != nil {
			fmt.Fprintf(stderr, "landing: %v\n", err)
			return 1
		}
		if reason != "" {
			encoded, err := json.Marshal(map[string]any{"decision": "block", "reason": reason})
			if err != nil {
				fmt.Fprintf(stderr, "landing: %v\n", err)
				return 1
			}
			fmt.Fprintln(stdout, string(encoded))
		}
		return 0
	}
}

// laneItemBase reads the lane's item_base_sha, the boundary of the whole item.
func laneItemBase(durable, cwd string) string {
	laneDir := run.ResolveLaneDir(durable, cwd)
	if laneDir == "" {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(laneDir, "item_base_sha"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

// postStageBase returns the staged base that a node base pinned at head has moved past, or ""
// when head is not such a pin. A rebase that recorded head as its target is not a pin.
func postStageBase(durable, cwd, supplied, head string) string {
	rb, ok, err := run.ReadRebasedBase(durable)
	// A rebase that moved HEAD onto head is not a pin. A no-op rebase (from == to == head)
	// did not move HEAD, so head is still the post-stage commit and the staged base applies.
	if err == nil && ok && strings.TrimSpace(rb.RebasedToHead) == head && strings.TrimSpace(rb.RebasedFromHead) != head {
		return ""
	}
	candidates := []string{strings.TrimSpace(supplied)}
	if err == nil && ok {
		candidates = append(candidates, strings.TrimSpace(rb.StagedBaseSHA))
	}
	for _, cand := range candidates {
		if cand != "" && cand != head && isAncestorOf(cwd, cand, head) {
			return cand
		}
	}
	return ""
}

func isAncestorOf(cwd, ancestor, descendant string) bool {
	cmd := exec.Command("git", "merge-base", "--is-ancestor", ancestor, descendant)
	cmd.Dir = cwd
	return cmd.Run() == nil
}
