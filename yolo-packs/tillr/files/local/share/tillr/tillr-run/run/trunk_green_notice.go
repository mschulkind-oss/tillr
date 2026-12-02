package run

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// TrunkGreenAckFile is the per-run acknowledgement file in run.DurableDir
// recording the last target_sha surfaced to the worker at a turn gap.
const TrunkGreenAckFile = "trunk-green-ack.json"

// TrunkGreenStatus mirrors <lane>/trunk-green.json written by tillr-drain.
type TrunkGreenStatus struct {
	Seq            int      `json:"seq"`
	State          string   `json:"state"`
	StagedBaseSHA  string   `json:"staged_base_sha"`
	TargetSHA      string   `json:"target_sha"`
	GreenSHA       string   `json:"green_sha,omitempty"`
	RepairedChecks []string `json:"repaired_checks,omitempty"`
	Reason         string   `json:"reason,omitempty"`
	UpdatedAt      string   `json:"updated_at"`
}

// TrunkGreenAck is the JSON payload stored in <durableDir>/trunk-green-ack.json.
type TrunkGreenAck struct {
	TargetSHA string `json:"target_sha"`
	Seq       int    `json:"seq,omitempty"`
	State     string `json:"state,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

// ResolveLaneDir resolves the lane directory holding trunk-green.json from
// environment variables, durableDir, or worktree.
func ResolveLaneDir(durableDir, worktree string) string {
	if strings.TrimSpace(durableDir) != "" {
		cleanDurable := filepath.Clean(durableDir)
		parent := filepath.Dir(cleanDurable)
		base := filepath.Base(parent)
		if base == "scratch" || base == "durable" {
			return filepath.Dir(parent)
		}
	}
	laneRoot := strings.TrimSpace(os.Getenv("TILLR_LANE_ROOT"))
	laneID := strings.TrimSpace(os.Getenv("TILLR_LANE_ID"))
	if laneRoot != "" && laneID != "" {
		return filepath.Join(laneRoot, laneID)
	}
	if strings.TrimSpace(worktree) != "" {
		return filepath.Dir(filepath.Clean(worktree))
	}
	return ""
}

// ReadTrunkGreen reads <laneDir>/trunk-green.json.
// Returns (TrunkGreenStatus{}, false, nil) when the file is absent.
func ReadTrunkGreen(laneDir string) (TrunkGreenStatus, bool, error) {
	if strings.TrimSpace(laneDir) == "" {
		return TrunkGreenStatus{}, false, nil
	}
	raw, err := os.ReadFile(filepath.Join(laneDir, "trunk-green.json"))
	if err != nil {
		if os.IsNotExist(err) {
			return TrunkGreenStatus{}, false, nil
		}
		return TrunkGreenStatus{}, false, err
	}
	var st TrunkGreenStatus
	if err := json.Unmarshal(raw, &st); err != nil {
		return TrunkGreenStatus{}, false, fmt.Errorf("decoding trunk-green.json: %w", err)
	}
	return st, true, nil
}

// ReadTrunkGreenAck reads <durableDir>/trunk-green-ack.json.
// Returns (TrunkGreenAck{}, false, nil) when the file is absent.
func ReadTrunkGreenAck(durableDir string) (TrunkGreenAck, bool, error) {
	if strings.TrimSpace(durableDir) == "" {
		return TrunkGreenAck{}, false, nil
	}
	raw, err := os.ReadFile(filepath.Join(durableDir, TrunkGreenAckFile))
	if err != nil {
		if os.IsNotExist(err) {
			return TrunkGreenAck{}, false, nil
		}
		return TrunkGreenAck{}, false, err
	}
	var ack TrunkGreenAck
	if err := json.Unmarshal(raw, &ack); err != nil {
		return TrunkGreenAck{}, false, fmt.Errorf("decoding %s: %w", TrunkGreenAckFile, err)
	}
	return ack, true, nil
}

// WriteTrunkGreenAckAtomic atomically writes <durableDir>/trunk-green-ack.json.
func WriteTrunkGreenAckAtomic(durableDir string, ack TrunkGreenAck) error {
	if strings.TrimSpace(durableDir) == "" {
		return fmt.Errorf("durable directory is required to write %s", TrunkGreenAckFile)
	}
	if err := os.MkdirAll(durableDir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(ack, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(durableDir, "."+TrunkGreenAckFile+".*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, filepath.Join(durableDir, TrunkGreenAckFile)); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func isActionableTrunkGreenState(state string) bool {
	return state == "green-advanced" || state == "check-repaired-on-tip"
}

// CheckTurnGapTrunkGreen inspects <lane>/trunk-green.json and returns a single
// steering notice per monotonic target_sha for actionable transitions
// ("green-advanced" or "check-repaired-on-tip"), recording the acknowledgement
// in <durableDir>/trunk-green-ack.json. Returns ("", nil) when absent,
// state == "base-proved", already at effectiveBase, or already acknowledged.
func CheckTurnGapTrunkGreen(durableDir, worktree, stagedBase, rebaseTool string) (string, error) {
	if strings.TrimSpace(durableDir) == "" {
		return "", nil
	}
	laneDir := ResolveLaneDir(durableDir, worktree)
	if laneDir == "" {
		return "", nil
	}
	tg, ok, err := ReadTrunkGreen(laneDir)
	if err != nil || !ok {
		return "", nil
	}
	if !isActionableTrunkGreenState(strings.TrimSpace(tg.State)) {
		return "", nil
	}
	target := strings.TrimSpace(tg.TargetSHA)
	if target == "" {
		return "", nil
	}
	effectiveBase := ResolveEffectiveBase(durableDir, stagedBase)
	if target == effectiveBase {
		return "", nil
	}
	ack, ackOK, _ := ReadTrunkGreenAck(durableDir)
	if ackOK && strings.TrimSpace(ack.TargetSHA) == target {
		return "", nil
	}
	if err := WriteTrunkGreenAckAtomic(durableDir, TrunkGreenAck{
		TargetSHA: target,
		Seq:       tg.Seq,
		State:     tg.State,
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		return "", err
	}
	if strings.TrimSpace(rebaseTool) == "" {
		rebaseTool = "rebase_trunk"
	}
	oldShort := shortSHA(effectiveBase)
	if oldShort == "" {
		oldShort = "base"
	}
	targetShort := shortSHA(target)
	checks := strings.Join(tg.RepairedChecks, ", ")
	if checks == "" {
		checks = "trunk"
	}
	return fmt.Sprintf(
		"Trunk update: your base %s had unproved/red checks (%s) that are now cleared at %s (%s). If base failures affect your tests or you are ready to verify before landing, call `%s` to rebase onto %s and advance your recorded base. If your work is unaffected right now, you may keep working.",
		oldShort, checks, targetShort, tg.State, rebaseTool, targetShort,
	), nil
}

func parseReportedChecks(raw string) []string {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	})
	var out []string
	for _, f := range fields {
		f = strings.Trim(f, "`'\"")
		if f != "" {
			out = append(out, f)
		}
	}
	return out
}

// CheckObstacleTrunkGuard returns a non-empty refusal message when
// <lane>/trunk-green.json already clears the reported check(s) at a newer
// target_sha than effectiveBase, so `obstacle(kind: "trunk")` returns in-process
// instead of parking the run.
func CheckObstacleTrunkGuard(durableDir, worktree, stagedBase, checksField, rebaseTool string) string {
	laneDir := ResolveLaneDir(durableDir, worktree)
	if laneDir == "" {
		return ""
	}
	tg, ok, err := ReadTrunkGreen(laneDir)
	if err != nil || !ok {
		return ""
	}
	state := strings.TrimSpace(tg.State)
	if !isActionableTrunkGreenState(state) {
		return ""
	}
	target := strings.TrimSpace(tg.TargetSHA)
	if target == "" {
		return ""
	}
	effectiveBase := ResolveEffectiveBase(durableDir, stagedBase)
	if target == effectiveBase {
		return ""
	}
	if state == "check-repaired-on-tip" {
		if len(tg.RepairedChecks) == 0 {
			return ""
		}
		repaired := make(map[string]bool, len(tg.RepairedChecks))
		for _, c := range tg.RepairedChecks {
			if c = strings.TrimSpace(c); c != "" {
				repaired[c] = true
			}
		}
		for _, c := range parseReportedChecks(checksField) {
			if !repaired[c] {
				return ""
			}
		}
	}
	if strings.TrimSpace(rebaseTool) == "" {
		rebaseTool = "rebase_trunk"
	}
	checksLabel := strings.TrimSpace(checksField)
	if checksLabel == "" {
		checksLabel = strings.Join(tg.RepairedChecks, ", ")
	}
	if checksLabel == "" {
		checksLabel = "the reported check(s)"
	}
	targetShort := shortSHA(target)
	return fmt.Sprintf(
		"Trunk update already cleared %s at %s (%s). Call `%s` to rebase onto %s and re-run your check instead of filing a trunk obstacle.",
		checksLabel, targetShort, state, rebaseTool, targetShort,
	)
}
