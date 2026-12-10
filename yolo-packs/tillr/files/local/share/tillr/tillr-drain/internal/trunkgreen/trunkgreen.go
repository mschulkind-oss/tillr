package trunkgreen

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/lanepool"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	// FileName is the monotonic lane status file written outside <lane>/worktree.
	FileName = "trunk-green.json"

	// UnprovedMarkerFile records that a lane was staged on an unproved or red base
	// so a subsequent refs/tillr/green catch-up emits base-proved even if it
	// happens before the first loop tick.
	UnprovedMarkerFile = ".trunk-green-unproved"

	StateBaseProved         = "base-proved"
	StateGreenAdvanced      = "green-advanced"
	StateCheckRepairedOnTip = "check-repaired-on-tip"
)

// Status is the JSON payload stored in <lane>/trunk-green.json.
type Status struct {
	Seq            int      `json:"seq"`
	State          string   `json:"state"`
	StagedBaseSHA  string   `json:"staged_base_sha"`
	TargetSHA      string   `json:"target_sha"`
	GreenSHA       string   `json:"green_sha,omitempty"`
	RepairedChecks []string `json:"repaired_checks,omitempty"`
	Reason         string   `json:"reason,omitempty"`
	UpdatedAt      string   `json:"updated_at"`
}

// Read reads <lane>/trunk-green.json. Returns (Status{}, false, nil) when absent.
func Read(laneDir string) (Status, bool, error) {
	if laneDir == "" {
		return Status{}, false, nil
	}
	raw, err := os.ReadFile(filepath.Join(laneDir, FileName))
	if err != nil {
		if os.IsNotExist(err) {
			return Status{}, false, nil
		}
		return Status{}, false, err
	}
	var st Status
	if err := json.Unmarshal(raw, &st); err != nil {
		return Status{}, false, err
	}
	return st, true, nil
}

// Reset removes <lane>/trunk-green.json, <lane>/trunk-overlap.json, and any staged-unproved marker on fresh
// item staging so stale notices never leak across items.
func Reset(laneDir string) error {
	if laneDir == "" {
		return nil
	}
	for _, name := range []string{FileName, OverlapFileName, UnprovedMarkerFile} {
		if err := os.Remove(filepath.Join(laneDir, name)); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

// MarkStagedUnproved records that the lane was staged on an unproved or red base.
func MarkStagedUnproved(laneDir, baseSHA string) error {
	if laneDir == "" || baseSHA == "" {
		return nil
	}
	return writeAtomic(laneDir, UnprovedMarkerFile, []byte(strings.TrimSpace(baseSHA)+"\n"))
}

// HasUnprovedMarker reports whether the lane was staged on an unproved or red base.
func HasUnprovedMarker(laneDir string) bool {
	if laneDir == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(laneDir, UnprovedMarkerFile))
	return err == nil
}

// ClearUnprovedMarker removes the staged-unproved marker once proved or reset.
func ClearUnprovedMarker(laneDir string) error {
	if laneDir == "" {
		return nil
	}
	if err := os.Remove(filepath.Join(laneDir, UnprovedMarkerFile)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func writeAtomic(dir, name string, data []byte) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+name+".*.tmp")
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
	if err := os.Rename(tmpPath, filepath.Join(dir, name)); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func normalizeChecks(checks []string) []string {
	if len(checks) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(checks))
	out := make([]string, 0, len(checks))
	for _, c := range checks {
		c = strings.TrimSpace(c)
		if c == "" || seen[c] {
			continue
		}
		seen[c] = true
		out = append(out, c)
	}
	slices.Sort(out)
	return out
}

func stateRank(state string) int {
	switch state {
	case StateBaseProved:
		return 1
	case StateCheckRepairedOnTip:
		return 2
	case StateGreenAdvanced:
		return 3
	default:
		return 0
	}
}

// WriteMonotonic atomically writes next to <lane>/trunk-green.json only when it
// advances monotonically along trunk ancestry (or upgrades state at the same target).
func WriteMonotonic(ctx context.Context, root, laneDir string, next Status) (Status, bool, error) {
	if laneDir == "" || next.TargetSHA == "" || next.State == "" {
		return Status{}, false, nil
	}
	next.RepairedChecks = normalizeChecks(next.RepairedChecks)
	existing, hasExisting, readErr := Read(laneDir)
	if readErr != nil {
		// Treat corrupt JSON as absent so a broken file is repaired cleanly.
		hasExisting = false
	}
	if hasExisting && existing.TargetSHA != "" {
		if existing.StagedBaseSHA != "" {
			next.StagedBaseSHA = existing.StagedBaseSHA
		}
		if next.TargetSHA != existing.TargetSHA {
			ahead, err := lanepool.ContainsCommit(ctx, root, existing.TargetSHA, next.TargetSHA)
			if err != nil {
				return existing, false, err
			}
			if !ahead {
				return existing, false, nil
			}
		} else {
			if stateRank(next.State) < stateRank(existing.State) {
				return existing, false, nil
			}
			if next.State == existing.State &&
				next.GreenSHA == existing.GreenSHA &&
				slices.Equal(existing.RepairedChecks, next.RepairedChecks) {
				return existing, false, nil
			}
		}
		next.Seq = existing.Seq + 1
	} else {
		next.Seq = 1
	}
	if next.UpdatedAt == "" {
		next.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	body, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return Status{}, false, err
	}
	body = append(body, '\n')
	if err := writeAtomic(laneDir, FileName, body); err != nil {
		return Status{}, false, err
	}
	if next.State == StateBaseProved || next.State == StateGreenAdvanced {
		_ = ClearUnprovedMarker(laneDir)
	}
	return next, true, nil
}

// EvaluateInput holds the inputs needed to evaluate trunk-green transitions for one lane.
type EvaluateInput struct {
	Root      string
	LaneDir   string
	MainSHA   string
	GreenSHA  string
	BaseSHA   string
	StorePath string
	Now       time.Time

	// Optional precomputed per-pass values to avoid repeated git/SQLite calls across lanes.
	BaseInGreen          *bool
	RepairedSHA          *string
	StoreRedChecksLoaded bool
	StoreRedChecks       []string
}

// ReadStoreRedChecks reads open trunk-fixer check IDs from an already-open store reader.
func ReadStoreRedChecks(r *store.Reader) ([]string, error) {
	rows, err := r.Query(`SELECT COALESCE(c.text, '') FROM items i LEFT JOIN item_criteria c ON i.item_id = c.item_id AND c.criterion_id = 'trunk-green' WHERE i.item_id LIKE 'fixer-main-%' AND i.state NOT IN ('done', 'dropped', 'resolved-elsewhere', 'superseded')`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var checks []string
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			return nil, err
		}
		for _, line := range strings.Split(text, "\n") {
			line = strings.TrimSpace(line)
			if after, ok := strings.CutPrefix(line, "check:"); ok {
				if id := strings.TrimSpace(after); id != "" {
					checks = append(checks, id)
				}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return normalizeChecks(checks), nil
}

// EvaluateLane evaluates whether an active non-excluded lane's <lane>/trunk-green.json
// should be written or monotonically advanced. Lanes started on an already-proved
// healthy base are left completely untouched.
func EvaluateLane(ctx context.Context, in EvaluateInput) (Status, bool, error) {
	if in.Root == "" || in.LaneDir == "" || in.MainSHA == "" || in.BaseSHA == "" {
		return Status{}, false, nil
	}
	existing, hasExisting, readErr := Read(in.LaneDir)
	if readErr != nil {
		hasExisting = false
	}

	// Fast path: a lane that already reached a proved green state stays untouched
	// without spawning any git subprocesses.
	if hasExisting && (existing.State == StateGreenAdvanced || existing.State == StateBaseProved) {
		return Status{}, false, nil
	}
	hasMarker := HasUnprovedMarker(in.LaneDir)

	baseInGreen := false
	if in.BaseInGreen != nil {
		baseInGreen = *in.BaseInGreen
	} else if in.GreenSHA != "" {
		var err error
		baseInGreen, err = lanepool.ContainsCommit(ctx, in.Root, in.BaseSHA, in.GreenSHA)
		if err != nil {
			return Status{}, false, err
		}
	}

	// Fast path: a lane whose base was already proved green when staged (no marker,
	// no prior trunk-green.json) stays untouched so unrelated sibling landings never churn it.
	if baseInGreen && !hasMarker && !hasExisting {
		return Status{}, false, nil
	}

	now := in.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	stamp := now.UTC().Format(time.RFC3339)

	var repairedSHA string
	if in.RepairedSHA != nil {
		repairedSHA = *in.RepairedSHA
	} else {
		var err error
		repairedSHA, err = fixer.RecordedTrunkRepair(ctx, in.Root, in.MainSHA)
		if err != nil {
			return Status{}, false, err
		}
	}
	hasRepairPastBase := false
	if repairedSHA != "" && repairedSHA != in.BaseSHA {
		ok, err := lanepool.ContainsCommit(ctx, in.Root, in.BaseSHA, repairedSHA)
		if err != nil {
			return Status{}, false, err
		}
		hasRepairPastBase = ok
	}

	redChecks := collectRedChecks(ctx, in.Root, in.StorePath, in.BaseSHA, in.StoreRedChecksLoaded, in.StoreRedChecks)
	if hasExisting {
		redChecks = normalizeChecks(append(redChecks, existing.RepairedChecks...))
	}

	if baseInGreen {
		if hasRepairPastBase {
			return WriteMonotonic(ctx, in.Root, in.LaneDir, Status{
				State:          StateGreenAdvanced,
				StagedBaseSHA:  in.BaseSHA,
				TargetSHA:      in.GreenSHA,
				GreenSHA:       in.GreenSHA,
				RepairedChecks: redChecks,
				Reason:         fmt.Sprintf("trunk repair landed and refs/tillr/green proved %s", shortSHA(in.GreenSHA)),
				UpdatedAt:      stamp,
			})
		}
		if hasExisting && existing.State == StateCheckRepairedOnTip {
			return WriteMonotonic(ctx, in.Root, in.LaneDir, Status{
				State:          StateGreenAdvanced,
				StagedBaseSHA:  in.BaseSHA,
				TargetSHA:      in.GreenSHA,
				GreenSHA:       in.GreenSHA,
				RepairedChecks: existing.RepairedChecks,
				Reason:         fmt.Sprintf("refs/tillr/green proved %s", shortSHA(in.GreenSHA)),
				UpdatedAt:      stamp,
			})
		}
		if hasMarker || (hasExisting && existing.State == StateBaseProved) {
			return WriteMonotonic(ctx, in.Root, in.LaneDir, Status{
				State:         StateBaseProved,
				StagedBaseSHA: in.BaseSHA,
				TargetSHA:     in.BaseSHA,
				GreenSHA:      in.GreenSHA,
				Reason:        fmt.Sprintf("refs/tillr/green caught up to %s with no repair", shortSHA(in.GreenSHA)),
				UpdatedAt:     stamp,
			})
		}
		return Status{}, false, nil
	}

	// Base is not yet in refs/tillr/green: check fast repair sources for check-repaired-on-tip.
	var repairTarget string
	var repaired []string
	if hasRepairPastBase {
		repairTarget = repairedSHA
		repaired = append(repaired, redChecks...)
	}

	if len(redChecks) > 0 {
		if proofTarget, proofChecks, err := findCheckProofRepair(ctx, in.Root, in.MainSHA, in.BaseSHA, redChecks); err == nil && proofTarget != "" {
			if repairTarget == "" {
				repairTarget = proofTarget
			} else if newer, err := lanepool.ContainsCommit(ctx, in.Root, repairTarget, proofTarget); err == nil && newer {
				repairTarget = proofTarget
			}
			repaired = append(repaired, proofChecks...)
		}
		if removedChecks := findRemovedChecks(ctx, in.Root, in.BaseSHA, in.MainSHA, redChecks); len(removedChecks) > 0 {
			repairTarget = in.MainSHA
			repaired = append(repaired, removedChecks...)
		}
	}

	if repairTarget == "" || repairTarget == in.BaseSHA {
		return Status{}, false, nil
	}
	repaired = normalizeChecks(repaired)
	return WriteMonotonic(ctx, in.Root, in.LaneDir, Status{
		State:          StateCheckRepairedOnTip,
		StagedBaseSHA:  in.BaseSHA,
		TargetSHA:      repairTarget,
		GreenSHA:       in.GreenSHA,
		RepairedChecks: repaired,
		Reason:         fmt.Sprintf("trunk repaired check(s) at %s ahead of heavy proof", shortSHA(repairTarget)),
		UpdatedAt:      stamp,
	})
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func collectRedChecks(ctx context.Context, root, storePath, baseSHA string, storeLoaded bool, preloadedStoreChecks []string) []string {
	var checks []string
	if dir, err := heavy.Directory(ctx, root); err == nil {
		if raw, err := os.ReadFile(filepath.Join(dir, "heavy.json")); err == nil {
			var run heavy.HeavyRun
			if json.Unmarshal(raw, &run) == nil && run.TipSHA != "" {
				covers, err := lanepool.ContainsCommit(ctx, root, run.TipSHA, baseSHA)
				if err == nil && covers {
					for _, c := range run.Checks {
						if strings.EqualFold(c.Result, "fail") || c.RevertedBy != "" || len(c.Disabled) > 0 {
							checks = append(checks, c.CheckID)
						}
					}
				}
			}
		}
	}
	if storeLoaded {
		checks = append(checks, preloadedStoreChecks...)
	} else if storePath != "" {
		if r, err := store.OpenRead(ctx, storePath); err == nil {
			defer r.Close()
			_ = r.ReadTx(ctx, func(reader *store.Reader) error {
				sc, err := ReadStoreRedChecks(reader)
				if err != nil {
					return err
				}
				checks = append(checks, sc...)
				return nil
			})
		}
	}
	return normalizeChecks(checks)
}

func findCheckProofRepair(ctx context.Context, root, mainSHA, baseSHA string, redChecks []string) (string, []string, error) {
	proofs, err := fixer.ReadCheckProofs(ctx, root)
	if err != nil {
		return "", nil, err
	}
	var bestCommit string
	var passed []string
	for _, p := range proofs {
		if p.Commit == "" || p.Commit == baseSHA {
			continue
		}
		afterBase, err := lanepool.ContainsCommit(ctx, root, baseSHA, p.Commit)
		if err != nil || !afterBase {
			continue
		}
		onMain, err := lanepool.ContainsCommit(ctx, root, p.Commit, mainSHA)
		if err != nil || !onMain {
			continue
		}
		var matched []string
		for _, id := range redChecks {
			if _, ok := p.At[id]; ok {
				matched = append(matched, id)
			}
		}
		if len(matched) == 0 {
			continue
		}
		if bestCommit == "" {
			bestCommit = p.Commit
			passed = matched
		} else if newer, err := lanepool.ContainsCommit(ctx, root, bestCommit, p.Commit); err == nil && newer {
			bestCommit = p.Commit
			passed = append(passed, matched...)
		}
	}
	return bestCommit, normalizeChecks(passed), nil
}

func findRemovedChecks(ctx context.Context, root, baseSHA, mainSHA string, redChecks []string) []string {
	checksDir, err := settings.ReadChecksDir(root)
	if err != nil || checksDir == "" {
		checksDir = "tools/gate/checks"
	}
	var removed []string
	for _, id := range redChecks {
		if id == "" || strings.Contains(id, ":") || strings.Contains(id, "/") {
			continue
		}
		rel := filepath.ToSlash(filepath.Join(checksDir, id+".json"))
		if !gitObjectExists(ctx, root, baseSHA+":"+rel) {
			continue
		}
		if !gitObjectExists(ctx, root, mainSHA+":"+rel) {
			removed = append(removed, id)
		}
	}
	return removed
}

func gitObjectExists(ctx context.Context, root, spec string) bool {
	cmd := exec.CommandContext(ctx, "git", "--no-optional-locks", "-C", root, "cat-file", "-e", spec)
	return cmd.Run() == nil
}
