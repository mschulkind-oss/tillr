package heavy

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	// CheckWatermarksFile is the authoritative per-check watermark ledger under tillr-gate/.
	CheckWatermarksFile = "check-watermarks.json"
	// CheckWatermarksVersion is the current schema version of CheckWatermarks.
	CheckWatermarksVersion = 1
)

// CheckWatermark records the proof state and effective scope of one named check.
type CheckWatermark struct {
	CheckID          string    `json:"check_id"`
	Status           string    `json:"status"`
	GreenCommit      string    `json:"green_commit,omitempty"`
	GreenTreeSHA     string    `json:"green_tree_sha,omitempty"`
	ProvedAt         time.Time `json:"proved_at,omitempty"`
	CarriedFrom      string    `json:"carried_from,omitempty"`
	LastJudgedCommit string    `json:"last_judged_commit,omitempty"`
	RedSinceCommit   string    `json:"red_since_commit,omitempty"`
	RedSinceAt       time.Time `json:"red_since_at,omitempty"`
	Reads            []string  `json:"reads,omitempty"`
	ObservedReads    []string  `json:"observed_reads,omitempty"`
	EffectiveReads   []string  `json:"effective_reads,omitempty"`
	Remember         *bool     `json:"remember,omitempty"`
	FailingUnits     []string  `json:"failing_units,omitempty"`
	FixerItem        string    `json:"fixer_item,omitempty"`
}

// CheckWatermarks is the versioned ledger stored in check-watermarks.json.
type CheckWatermarks struct {
	Version   int                       `json:"version"`
	UpdatedAt time.Time                 `json:"updated_at"`
	Checks    map[string]CheckWatermark `json:"checks"`
}

// WatermarkVerdict describes one check outcome passed to AdvanceWatermark.
// When Outcome is empty, AdvanceWatermark evaluates carry-forward across changedSincePrior.
type WatermarkVerdict struct {
	CheckID       string
	Outcome       checkresult.Outcome
	Reads         []string
	ObservedReads []string
	Remember      *bool
	FailingUnits  []string
	FixerItem     string
}

// CheckDeclaration carries the active declaration metadata needed for migration and pruning.
type CheckDeclaration struct {
	CheckID  string
	Reads    []string
	Remember *bool
}

// ReadsCoverPath answers whether any declared read path covers path.
func ReadsCoverPath(reads []string, path string) bool {
	path = strings.TrimPrefix(filepath.ToSlash(filepath.Clean(path)), "./")
	for _, r := range reads {
		r = strings.TrimPrefix(filepath.ToSlash(filepath.Clean(r)), "./")
		if r == "." || r == "" || path == r || strings.HasPrefix(path, r+"/") {
			return true
		}
	}
	return false
}

// EffectiveCheckReads resolves the effective scope for a check: observed_reads when
// non-empty on a red check, otherwise declared reads, falling back to ["."] when empty.
func EffectiveCheckReads(status string, reads, observedReads []string) []string {
	if status == "red" && len(observedReads) > 0 {
		return slices.Clone(observedReads)
	}
	if len(reads) > 0 {
		return slices.Clone(reads)
	}
	return []string{"."}
}

func isWholeTreeReads(reads []string) bool {
	if len(reads) == 0 {
		return true
	}
	for _, r := range reads {
		cleaned := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(r)), "./")
		if cleaned == "." || cleaned == "" {
			return true
		}
	}
	return false
}

// ScopesOverlap reports whether any path in candidatePaths overlaps checkReads using
// ReadsCoverPath prefix semantics. Empty candidatePaths returns (false, nil).
// Empty checkReads falls back to whole-tree ["."].
func ScopesOverlap(candidatePaths, checkReads []string) (bool, []string) {
	if len(candidatePaths) == 0 {
		return false, nil
	}
	effective := checkReads
	if len(effective) == 0 {
		effective = []string{"."}
	}
	seen := make(map[string]struct{}, len(candidatePaths))
	var matched []string
	for _, raw := range candidatePaths {
		p := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(raw)), "./")
		if p == "" || p == "." {
			continue
		}
		if ReadsCoverPath(effective, p) {
			if _, ok := seen[p]; !ok {
				seen[p] = struct{}{}
				matched = append(matched, p)
			}
		}
	}
	if len(matched) == 0 {
		return false, nil
	}
	slices.Sort(matched)
	return true, matched
}

// WatermarkScopesOverlap resolves observed_reads vs declared reads on wm and calls ScopesOverlap.
func WatermarkScopesOverlap(candidatePaths []string, wm CheckWatermark) (bool, []string) {
	if len(candidatePaths) == 0 {
		return false, nil
	}
	reads := wm.Reads
	if len(reads) == 0 {
		reads = wm.EffectiveReads
	}
	effective := EffectiveCheckReads(wm.Status, reads, wm.ObservedReads)
	return ScopesOverlap(candidatePaths, effective)
}

// AdvanceWatermark is the pure state transition for one check's watermark.
func AdvanceWatermark(prior CheckWatermark, tip, tipTree string, changedSincePrior []string, verdict WatermarkVerdict, now time.Time) CheckWatermark {
	next := prior
	if verdict.CheckID != "" {
		next.CheckID = verdict.CheckID
	}
	if verdict.Reads != nil {
		next.Reads = slices.Clone(verdict.Reads)
	}
	if verdict.Remember != nil {
		next.Remember = verdict.Remember
	}

	if verdict.Outcome == "" {
		if prior.Status != "green" || prior.GreenCommit == "" || tip == "" || tip == prior.GreenCommit {
			return prior
		}
		if next.Remember != nil && !*next.Remember {
			return prior
		}
		eff := prior.EffectiveReads
		if len(eff) == 0 {
			eff = EffectiveCheckReads("green", next.Reads, nil)
		}
		if isWholeTreeReads(eff) {
			return prior
		}
		if overlap, _ := ScopesOverlap(changedSincePrior, eff); overlap {
			return prior
		}
		next.GreenCommit = tip
		next.GreenTreeSHA = tipTree
		next.CarriedFrom = prior.GreenCommit
		next.LastJudgedCommit = tip
		next.EffectiveReads = slices.Clone(eff)
		return next
	}

	switch verdict.Outcome {
	case checkresult.Pass:
		next.Status = "green"
		next.GreenCommit = tip
		next.GreenTreeSHA = tipTree
		next.ProvedAt = now.UTC()
		next.LastJudgedCommit = tip
		next.CarriedFrom = ""
		next.RedSinceCommit = ""
		next.RedSinceAt = time.Time{}
		next.FailingUnits = nil
		next.FixerItem = ""
		next.ObservedReads = nil
		next.EffectiveReads = EffectiveCheckReads("green", next.Reads, nil)
	case checkresult.Fail:
		next.Status = "red"
		next.LastJudgedCommit = tip
		if prior.Status != "red" || prior.RedSinceCommit == "" {
			next.RedSinceCommit = tip
			next.RedSinceAt = now.UTC()
		}
		next.ObservedReads = slices.Clone(verdict.ObservedReads)
		next.EffectiveReads = EffectiveCheckReads("red", next.Reads, next.ObservedReads)
		next.FailingUnits = slices.Clone(verdict.FailingUnits)
		if verdict.FixerItem != "" {
			next.FixerItem = verdict.FixerItem
		}
	default:
		next.Status = "unknown"
		next.LastJudgedCommit = tip
		next.ObservedReads = nil
		next.EffectiveReads = EffectiveCheckReads("unknown", next.Reads, nil)
	}
	return next
}

// ReadActiveHeavyDeclarations reads active scope="tree", tier="heavy" check declarations.
// If the configured checks directory does not exist, it returns (nil, nil).
func ReadActiveHeavyDeclarations(root string) (map[string]CheckDeclaration, error) {
	if root == "" {
		return nil, nil
	}
	configured, err := settings.ReadChecksDir(root)
	if err != nil {
		return nil, nil
	}
	checksDir := filepath.Join(root, filepath.FromSlash(configured))
	entries, err := os.ReadDir(checksDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	decls := make(map[string]CheckDeclaration)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(checksDir, entry.Name()))
		if err != nil {
			return nil, err
		}
		var check struct {
			ID       string   `json:"id"`
			Scope    string   `json:"scope"`
			Tier     string   `json:"tier"`
			Reads    []string `json:"reads"`
			Remember *bool    `json:"remember"`
		}
		if err := json.Unmarshal(raw, &check); err != nil {
			return nil, err
		}
		if check.Scope == "tree" && check.Tier == "heavy" && check.ID != "" {
			decls[check.ID] = CheckDeclaration{
				CheckID:  check.ID,
				Reads:    check.Reads,
				Remember: check.Remember,
			}
		}
	}
	return decls, nil
}

// ReadCheckWatermarks loads check-watermarks.json, migrating from legacy files on first read,
// pruning deleted/renamed checks when activeChecks is non-nil, translating SHAs across
// trunk_rewrites when storePath is non-empty, and falling back to status="unknown" on corrupt JSON.
func ReadCheckWatermarks(ctx context.Context, root, dir, storePath string, activeChecks map[string]CheckDeclaration) (CheckWatermarks, error) {
	path := filepath.Join(dir, CheckWatermarksFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			wm := migrateCheckWatermarks(ctx, root, dir, activeChecks)
			if storePath != "" {
				if trErr := translateWatermarkSHAs(ctx, storePath, &wm); trErr != nil {
					return wm, trErr
				}
			}
			return wm, nil
		}
		return fallbackUnknownWatermarks(activeChecks), err
	}
	var wm CheckWatermarks
	if err := json.Unmarshal(raw, &wm); err != nil {
		return fallbackUnknownWatermarks(activeChecks), fmt.Errorf("corrupt %s: %w", CheckWatermarksFile, err)
	}
	if wm.Version != CheckWatermarksVersion || wm.Checks == nil {
		return fallbackUnknownWatermarks(activeChecks), fmt.Errorf("invalid %s: version=%d", CheckWatermarksFile, wm.Version)
	}
	applyActiveDeclarations(&wm, activeChecks)
	if storePath != "" {
		if trErr := translateWatermarkSHAs(ctx, storePath, &wm); trErr != nil {
			return wm, trErr
		}
	}
	return wm, nil
}

func fallbackUnknownWatermarks(activeChecks map[string]CheckDeclaration) CheckWatermarks {
	wm := CheckWatermarks{
		Version: CheckWatermarksVersion,
		Checks:  make(map[string]CheckWatermark, len(activeChecks)),
	}
	for id, decl := range activeChecks {
		wm.Checks[id] = CheckWatermark{
			CheckID:        id,
			Status:         "unknown",
			Reads:          slices.Clone(decl.Reads),
			EffectiveReads: EffectiveCheckReads("unknown", decl.Reads, nil),
			Remember:       decl.Remember,
		}
	}
	return wm
}

func applyActiveDeclarations(wm *CheckWatermarks, activeChecks map[string]CheckDeclaration) {
	if activeChecks == nil {
		return
	}
	for id := range wm.Checks {
		if _, ok := activeChecks[id]; !ok {
			delete(wm.Checks, id)
		}
	}
	for id, decl := range activeChecks {
		c, ok := wm.Checks[id]
		if !ok {
			wm.Checks[id] = CheckWatermark{
				CheckID:        id,
				Status:         "unknown",
				Reads:          slices.Clone(decl.Reads),
				EffectiveReads: EffectiveCheckReads("unknown", decl.Reads, nil),
				Remember:       decl.Remember,
			}
			continue
		}
		c.CheckID = id
		if decl.Reads != nil {
			c.Reads = slices.Clone(decl.Reads)
		}
		if decl.Remember != nil {
			c.Remember = decl.Remember
		}
		c.EffectiveReads = EffectiveCheckReads(c.Status, c.Reads, c.ObservedReads)
		wm.Checks[id] = c
	}
}

func migrateCheckWatermarks(ctx context.Context, root, dir string, activeChecks map[string]CheckDeclaration) CheckWatermarks {
	wm := CheckWatermarks{
		Version: CheckWatermarksVersion,
		Checks:  make(map[string]CheckWatermark),
	}

	// 1. Seed from green-<commit>.json or green.json.
	var greenProof GreenProof
	var greenCommit string
	if root != "" {
		greenCommit, _ = Green(ctx, root)
	}
	if greenCommit != "" {
		if raw, err := os.ReadFile(filepath.Join(dir, "green-"+greenCommit+".json")); err == nil {
			_ = json.Unmarshal(raw, &greenProof)
		}
	}
	if greenProof.Commit == "" {
		if raw, err := os.ReadFile(filepath.Join(dir, "green.json")); err == nil {
			_ = json.Unmarshal(raw, &greenProof)
		}
	}
	if greenProof.Commit != "" {
		for _, id := range greenProof.Passed {
			wm.Checks[id] = CheckWatermark{
				CheckID:          id,
				Status:           "green",
				GreenCommit:      greenProof.Commit,
				GreenTreeSHA:     greenProof.TreeSHA,
				ProvedAt:         greenProof.ProvedAt,
				CarriedFrom:      greenProof.CarriedFrom,
				LastJudgedCommit: greenProof.Commit,
			}
		}
	}

	// 2. Seed from heavy-progress.json.
	if raw, err := os.ReadFile(filepath.Join(dir, "heavy-progress.json")); err == nil {
		var prog struct {
			TipSHA   string                `json:"tip_sha"`
			Checks   map[string]HeavyCheck `json:"checks"`
			PassedAt map[string]time.Time  `json:"passed_at"`
		}
		if json.Unmarshal(raw, &prog) == nil && prog.TipSHA != "" {
			for id, chk := range prog.Checks {
				if classifyCheck(checkresult.Observation{Check: chk.CheckID, Source: checkresult.CachedRecord, Word: chk.Result}).Outcome != checkresult.Pass {
					continue
				}
				c := wm.Checks[id]
				c.CheckID = id
				c.Status = "green"
				c.GreenCommit = prog.TipSHA
				c.LastJudgedCommit = prog.TipSHA
				c.CarriedFrom = ""
				if at, ok := prog.PassedAt[id]; ok {
					c.ProvedAt = at
				}
				if len(chk.Reads) > 0 {
					c.Reads = slices.Clone(chk.Reads)
				}
				if chk.Remember != nil {
					c.Remember = chk.Remember
				}
				c.EffectiveReads = EffectiveCheckReads("green", c.Reads, nil)
				wm.Checks[id] = c
			}
		}
	}

	// 3. Overlay from heavy.json (preserving green_commit on red/unknown).
	if raw, err := os.ReadFile(filepath.Join(dir, "heavy.json")); err == nil {
		var run HeavyRun
		if json.Unmarshal(raw, &run) == nil {
			for _, chk := range run.Checks {
				if chk.CheckID == "" {
					continue
				}
				c := wm.Checks[chk.CheckID]
				c.CheckID = chk.CheckID
				if len(chk.Reads) > 0 {
					c.Reads = slices.Clone(chk.Reads)
				}
				if chk.Remember != nil {
					c.Remember = chk.Remember
				}
				if run.TipSHA != "" {
					c.LastJudgedCommit = run.TipSHA
				}
				switch classifyCheck(checkresult.Observation{Check: chk.CheckID, Source: checkresult.HeavyCheckWord, Word: chk.Result}).Outcome {
				case checkresult.Pass:
					c.Status = "green"
					if run.TipSHA != "" {
						c.GreenCommit = run.TipSHA
					}
					c.RedSinceCommit = ""
					c.RedSinceAt = time.Time{}
					c.FailingUnits = nil
					c.ObservedReads = nil
				case checkresult.Fail:
					c.Status = "red"
					if chk.FirstRedLanding != "" {
						c.RedSinceCommit = chk.FirstRedLanding
					} else if c.RedSinceCommit == "" && run.TipSHA != "" {
						c.RedSinceCommit = run.TipSHA
					}
					c.ObservedReads = slices.Clone(chk.ObservedReads)
					c.FailingUnits = slices.Clone(chk.FailingUnits)
				default:
					c.Status = "unknown"
					c.ObservedReads = nil
				}
				c.EffectiveReads = EffectiveCheckReads(c.Status, c.Reads, c.ObservedReads)
				wm.Checks[chk.CheckID] = c
			}
		}
	}

	applyActiveDeclarations(&wm, activeChecks)
	return wm
}

func translateWatermarkSHAs(ctx context.Context, storePath string, wm *CheckWatermarks) error {
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.ReadTx(ctx, func(r *store.Reader) error {
		for id, c := range wm.Checks {
			var err error
			if c.GreenCommit != "" {
				if c.GreenCommit, err = RewriteResolve(r, c.GreenCommit); err != nil {
					return err
				}
			}
			if c.LastJudgedCommit != "" {
				if c.LastJudgedCommit, err = RewriteResolve(r, c.LastJudgedCommit); err != nil {
					return err
				}
			}
			if c.RedSinceCommit != "" {
				if c.RedSinceCommit, err = RewriteResolve(r, c.RedSinceCommit); err != nil {
					return err
				}
			}
			if c.CarriedFrom != "" {
				if c.CarriedFrom, err = RewriteResolve(r, c.CarriedFrom); err != nil {
					return err
				}
			}
			wm.Checks[id] = c
		}
		return nil
	})
}
