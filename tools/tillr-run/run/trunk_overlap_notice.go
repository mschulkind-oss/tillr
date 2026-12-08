package run

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// TrunkOverlapAckFile is the per-run acknowledgement file in run.DurableDir
// recording the last trunk-overlap.json target_sha surfaced to the worker at a turn gap.
const TrunkOverlapAckFile = "trunk-overlap-ack.json"

// TrunkOverlapStatus mirrors <lane>/trunk-overlap.json written by tillr-drain.
type TrunkOverlapStatus struct {
	Seq              int      `json:"seq"`
	TargetSHA        string   `json:"target_sha"`
	OverlappingPaths []string `json:"overlapping_paths"`
	UpdatedAt        string   `json:"updated_at"`
}

// TrunkOverlapAck is the JSON payload stored in <durableDir>/trunk-overlap-ack.json.
type TrunkOverlapAck struct {
	TargetSHA string `json:"target_sha"`
	Seq       int    `json:"seq,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

// ReadTrunkOverlap reads <laneDir>/trunk-overlap.json.
// Returns (TrunkOverlapStatus{}, false, nil) when the file is absent.
func ReadTrunkOverlap(laneDir string) (TrunkOverlapStatus, bool, error) {
	if strings.TrimSpace(laneDir) == "" {
		return TrunkOverlapStatus{}, false, nil
	}
	raw, err := os.ReadFile(filepath.Join(laneDir, "trunk-overlap.json"))
	if err != nil {
		if os.IsNotExist(err) {
			return TrunkOverlapStatus{}, false, nil
		}
		return TrunkOverlapStatus{}, false, err
	}
	var st TrunkOverlapStatus
	if err := json.Unmarshal(raw, &st); err != nil {
		return TrunkOverlapStatus{}, false, fmt.Errorf("decoding trunk-overlap.json: %w", err)
	}
	return st, true, nil
}

// ReadTrunkOverlapAck reads <durableDir>/trunk-overlap-ack.json.
// Returns (TrunkOverlapAck{}, false, nil) when the file is absent.
func ReadTrunkOverlapAck(durableDir string) (TrunkOverlapAck, bool, error) {
	if strings.TrimSpace(durableDir) == "" {
		return TrunkOverlapAck{}, false, nil
	}
	raw, err := os.ReadFile(filepath.Join(durableDir, TrunkOverlapAckFile))
	if err != nil {
		if os.IsNotExist(err) {
			return TrunkOverlapAck{}, false, nil
		}
		return TrunkOverlapAck{}, false, err
	}
	var ack TrunkOverlapAck
	if err := json.Unmarshal(raw, &ack); err != nil {
		return TrunkOverlapAck{}, false, fmt.Errorf("decoding %s: %w", TrunkOverlapAckFile, err)
	}
	return ack, true, nil
}

// WriteTrunkOverlapAckAtomic atomically writes <durableDir>/trunk-overlap-ack.json.
func WriteTrunkOverlapAckAtomic(durableDir string, ack TrunkOverlapAck) error {
	if strings.TrimSpace(durableDir) == "" {
		return fmt.Errorf("durable directory is required to write %s", TrunkOverlapAckFile)
	}
	if err := os.MkdirAll(durableDir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(ack, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(durableDir, "."+TrunkOverlapAckFile+".*.tmp")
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
	if err := os.Rename(tmpPath, filepath.Join(durableDir, TrunkOverlapAckFile)); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// CheckTurnGapTrunkOverlap inspects <lane>/trunk-overlap.json and returns a single
// steering notice per monotonic target_sha, recording the acknowledgement in
// <durableDir>/trunk-overlap-ack.json. Returns ("", nil) when absent, empty,
// already at effectiveBase, or already acknowledged.
func CheckTurnGapTrunkOverlap(durableDir, worktree, stagedBase, rebaseTool string) (string, error) {
	if strings.TrimSpace(durableDir) == "" {
		return "", nil
	}
	laneDir := ResolveLaneDir(durableDir, worktree)
	if laneDir == "" {
		return "", nil
	}
	to, ok, err := ReadTrunkOverlap(laneDir)
	if err != nil || !ok {
		return "", nil
	}
	target := strings.TrimSpace(to.TargetSHA)
	if target == "" || len(to.OverlappingPaths) == 0 {
		return "", nil
	}
	effectiveBase := ResolveEffectiveBase(durableDir, stagedBase)
	if target == effectiveBase {
		return "", nil
	}
	ack, ackOK, _ := ReadTrunkOverlapAck(durableDir)
	if ackOK && strings.TrimSpace(ack.TargetSHA) == target {
		return "", nil
	}
	if err := WriteTrunkOverlapAckAtomic(durableDir, TrunkOverlapAck{
		TargetSHA: target,
		Seq:       to.Seq,
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		return "", err
	}
	if strings.TrimSpace(rebaseTool) == "" {
		rebaseTool = "rebase_trunk"
	}
	targetShort := shortSHA(target)
	pathsLabel := formatOverlapPaths(to.OverlappingPaths)
	return fmt.Sprintf(
		"Trunk overlap notice: a landing at %s modified path(s) you are touching (%s). Call `%s` (use `reconcile: true` if it reports a conflict) to rebase onto %s and advance your recorded base, or keep working if you prefer to resolve later.",
		targetShort, pathsLabel, rebaseTool, targetShort,
	), nil
}

func formatOverlapPaths(paths []string) string {
	const maxPaths = 10
	var cleaned []string
	for _, p := range paths {
		if p = strings.TrimSpace(p); p != "" {
			cleaned = append(cleaned, p)
		}
	}
	if len(cleaned) == 0 {
		return "shared files"
	}
	if len(cleaned) <= maxPaths {
		return strings.Join(cleaned, ", ")
	}
	return fmt.Sprintf("%s (+%d more)", strings.Join(cleaned[:maxPaths], ", "), len(cleaned)-maxPaths)
}
