package gatespans

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/testbudgets"
)

const (
	// SlowCheckCriterion is the criterion id on a filed slow-check maintenance item.
	SlowCheckCriterion = "reduce-check-slowness"

	// SlownessProfileFile is the per-run slowness profile filename emitted by tillr-gate.
	SlownessProfileFile = "gate.slowness-profile.json"
)

// SlowCheckBaseID answers the primary item id (`slow-check-<slug>`) for checkID.
func SlowCheckBaseID(checkID string) string {
	slug := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		case r == '.', r == '-', r == '_':
			return r
		default:
			return '-'
		}
	}, strings.TrimSpace(checkID))
	slug = strings.Trim(slug, "-")
	if slug == "" {
		slug = "check"
	}
	return drainmodel.SlowCheckPrefix + slug
}

func isKernelCPUSource(source string) bool {
	return source == "kernel task-clock counter" || source == "cgroup v2 cpu.stat"
}

// SlownessProfile mirrors gate.slowness-profile.json (record_version: 1).
type SlownessProfile struct {
	RecordVersion int                    `json:"record_version"`
	Kind          string                 `json:"kind"`
	VerdictID     string                 `json:"verdict_id,omitempty"`
	RunID         string                 `json:"run_id"`
	GeneratedAt   string                 `json:"generated_at,omitempty"`
	Checks        []SlownessCheckProfile `json:"checks"`
}

// SlownessCheckProfile records slowness metrics for one check in a gate run.
type SlownessCheckProfile struct {
	CheckID             string                      `json:"check_id"`
	Execution           string                      `json:"execution"`
	Result              string                      `json:"result,omitempty"`
	WallMS              int64                       `json:"wall_ms"`
	CPUTimeMS           int64                       `json:"cpu_time_ms"`
	CPUSource           string                      `json:"cpu_source"`
	CPUUtilizationRatio *float64                    `json:"cpu_utilization_ratio,omitempty"`
	Budget              SlownessBudget              `json:"budget"`
	TopTests            []SlownessTestEntry         `json:"top_tests"`
	Parallelism         json.RawMessage             `json:"parallelism,omitempty"`
	Builds              SlownessBuildsProfile       `json:"builds"`
	StructuralFindings  []SlownessStructuralFinding `json:"structural_findings"`
}

// SlownessBudget holds advisory CPU and wall targets and overruns for a check.
type SlownessBudget struct {
	CPUBudgetMS      *int64 `json:"cpu_budget_ms,omitempty"`
	WallTargetMS     *int64 `json:"wall_target_ms,omitempty"`
	OverCPUBudgetMS  *int64 `json:"over_cpu_budget_ms,omitempty"`
	OverWallTargetMS *int64 `json:"over_wall_target_ms,omitempty"`
}

// SlownessTestEntry records one slow test entry in a check profile.
type SlownessTestEntry struct {
	Package   string `json:"package"`
	Test      string `json:"test"`
	ElapsedMS int64  `json:"elapsed_ms"`
	Parallel  bool   `json:"parallel"`
	Cached    bool   `json:"cached"`
	Shard     int    `json:"shard,omitempty"`
}

// SlownessBuildsProfile records Go build invocation counts for a check.
type SlownessBuildsProfile struct {
	GoBuildInvocations   int                       `json:"go_build_invocations"`
	CachedPackages       int                       `json:"cached_packages"`
	UncachedPackages     int                       `json:"uncached_packages"`
	TestSubprocessBuilds []SlownessSubprocessBuild `json:"test_subprocess_builds"`
}

// SlownessSubprocessBuild records a test function that invokes `go build` subprocesses.
type SlownessSubprocessBuild struct {
	File  string `json:"file"`
	Test  string `json:"test"`
	Count int    `json:"count"`
}

// SlownessStructuralFinding records a static structural slowness finding for a check.
type SlownessStructuralFinding struct {
	Rule     string `json:"rule"`
	File     string `json:"file"`
	Symbol   string `json:"symbol"`
	Severity string `json:"severity"`
	Detail   string `json:"detail"`
}

type timingLine struct {
	RunID  string                          `json:"run_id"`
	Checks map[string]GateCheckMeasurement `json:"checks"`
}

type ranCheckObs struct {
	runID       string
	measurement GateCheckMeasurement
}

// EvaluateSlowCheckDrift evaluates rolling CPU and wall-clock drift across recent
// executed gate runs and files or refreshes deduplicated slow-check-<slug> items.
func EvaluateSlowCheckDrift(ctx context.Context, root, storePath, runID string, policy testbudgets.Policy, now time.Time) ([]string, error) {
	if !policy.Present || !policy.Drift.FileMaintenanceItem || root == "" || storePath == "" {
		return nil, nil
	}
	windowRuns := policy.Drift.WindowRuns
	minOver := policy.Drift.MinOverTargetRuns
	if windowRuns <= 0 || minOver <= 0 {
		return nil, nil
	}

	s, err := store.Open(ctx, storePath, false)
	if err != nil {
		return nil, err
	}
	defer s.Close()

	scanLimit := windowRuns * 10
	if scanLimit < 100 {
		scanLimit = 100
	}
	var runIDs []string
	seenRuns := map[string]bool{}
	if runID != "" {
		runIDs = append(runIDs, runID)
		seenRuns[runID] = true
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		rows, qErr := r.Query(`SELECT object_id FROM events INDEXED BY events_by_kind
			WHERE kind = ? AND object_id IS NOT NULL AND object_id != ''
			ORDER BY seq DESC LIMIT ?`, storelog.FastGateTimingKind, scanLimit)
		if qErr != nil {
			return qErr
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			if !seenRuns[id] {
				seenRuns[id] = true
				runIDs = append(runIDs, id)
			}
		}
		return rows.Err()
	}); err != nil {
		return nil, err
	}

	perCheck := map[string][]ranCheckObs{}
	latestRanChecks := map[string]bool{}
	for idx, rID := range runIDs {
		checks := readLatestTimingChecks(drainmodel.RunDir(root, rID))
		for checkID, m := range checks {
			if m.Execution != GateExecutionRan {
				continue
			}
			if runID != "" && idx == 0 && rID == runID {
				latestRanChecks[checkID] = true
			}
			if len(perCheck[checkID]) < windowRuns {
				perCheck[checkID] = append(perCheck[checkID], ranCheckObs{
					runID:       rID,
					measurement: m,
				})
			}
		}
	}

	var candidates []string
	if runID != "" {
		for checkID := range latestRanChecks {
			candidates = append(candidates, checkID)
		}
	} else {
		for checkID := range perCheck {
			candidates = append(candidates, checkID)
		}
	}
	sort.Strings(candidates)

	var affectedItems []string
	for _, checkID := range candidates {
		budget := policy.ResolveCheck(checkID)
		if budget.CPUBudgetMS == nil && budget.WallTargetMS == nil {
			continue
		}
		obs := perCheck[checkID]
		overCount := 0
		for _, o := range obs {
			m := o.measurement
			cpuOver := budget.CPUBudgetMS != nil && m.CPUTimeMS != nil && isKernelCPUSource(m.CPUSource) && *m.CPUTimeMS > *budget.CPUBudgetMS
			wallOver := budget.WallTargetMS != nil && m.WallMS != nil && *m.WallMS > *budget.WallTargetMS
			if cpuOver || wallOver {
				overCount++
			}
		}
		if overCount < minOver {
			continue
		}

		latestObs := obs[0]
		profileBytes, checkProf := loadSlownessProfileSnapshot(root, latestObs.runID, obs, checkID, budget, now)

		itemID, err := fileOrRefreshSlowCheck(ctx, s, root, checkID, latestObs.runID, overCount, len(obs), budget, checkProf, profileBytes, now)
		if err != nil {
			return affectedItems, err
		}
		if itemID != "" {
			affectedItems = append(affectedItems, itemID)
		}
	}
	return affectedItems, nil
}

func readLatestTimingChecks(runDir string) map[string]GateCheckMeasurement {
	f, err := os.Open(filepath.Join(runDir, GateTimingFile))
	if err != nil {
		return nil
	}
	defer f.Close()
	var latest map[string]GateCheckMeasurement
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var obs timingLine
		if json.Unmarshal([]byte(line), &obs) == nil && obs.Checks != nil {
			latest = obs.Checks
		}
	}
	return latest
}

func loadSlownessProfileSnapshot(root, latestRunID string, obs []ranCheckObs, checkID string, budget testbudgets.CheckBudget, now time.Time) ([]byte, SlownessCheckProfile) {
	for _, o := range obs {
		raw, err := os.ReadFile(filepath.Join(drainmodel.RunDir(root, o.runID), SlownessProfileFile))
		if err != nil {
			continue
		}
		var prof SlownessProfile
		if json.Unmarshal(raw, &prof) != nil {
			continue
		}
		for _, c := range prof.Checks {
			if c.CheckID == checkID {
				return raw, c
			}
		}
	}
	// Synthesize a minimal valid profile snapshot when gate.slowness-profile.json is absent.
	m := obs[0].measurement
	var wallMS, cpuMS int64
	if m.WallMS != nil {
		wallMS = *m.WallMS
	}
	if m.CPUTimeMS != nil {
		cpuMS = *m.CPUTimeMS
	}
	cp := SlownessCheckProfile{
		CheckID:            checkID,
		Execution:          m.Execution,
		WallMS:             wallMS,
		CPUTimeMS:          cpuMS,
		CPUSource:          m.CPUSource,
		Budget:             SlownessBudget{CPUBudgetMS: budget.CPUBudgetMS, WallTargetMS: budget.WallTargetMS},
		TopTests:           []SlownessTestEntry{},
		StructuralFindings: []SlownessStructuralFinding{},
	}
	prof := SlownessProfile{
		RecordVersion: 1,
		Kind:          "gate.slowness-profile",
		RunID:         latestRunID,
		GeneratedAt:   now.UTC().Format(time.RFC3339),
		Checks:        []SlownessCheckProfile{cp},
	}
	raw, _ := json.MarshalIndent(prof, "", "  ")
	return append(raw, '\n'), cp
}

func writeAtomicFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-profile-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, path)
}

func fileOrRefreshSlowCheck(
	ctx context.Context,
	s *store.Store,
	root, checkID, latestRunID string,
	overCount, windowCount int,
	budget testbudgets.CheckBudget,
	checkProf SlownessCheckProfile,
	profileBytes []byte,
	now time.Time,
) (string, error) {
	baseID := SlowCheckBaseID(checkID)
	var resultID string
	err := s.WriteTx(ctx, func(tx *store.Tx) error {
		declared, err := definition.ForReader(tx.Reader())
		if err != nil {
			return err
		}
		rows, qErr := tx.Query(`SELECT item_id, state FROM items WHERE item_id = ? OR item_id GLOB ? ORDER BY item_id ASC`,
			baseID, baseID+"-[0-9]*")
		if qErr != nil {
			return qErr
		}
		defer rows.Close()

		var openID string
		baseSeen := false
		maxSeq := 1
		for rows.Next() {
			var id, state string
			if err := rows.Scan(&id, &state); err != nil {
				return err
			}
			if id == baseID {
				baseSeen = true
			} else if suffix, ok := strings.CutPrefix(id, baseID+"-"); ok {
				if n, nErr := strconv.Atoi(suffix); nErr == nil && n > maxSeq {
					maxSeq = n
				}
			}
			if !declared.Parsed.IsFinished(state) && openID == "" {
				openID = id
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}

		if openID != "" {
			resultID = openID
			relProfile := filepath.ToSlash(filepath.Join(drainmodel.TillrDir, "profiles", openID+".json"))
			absProfile := filepath.Join(root, filepath.FromSlash(relProfile))
			if err := writeAtomicFile(absProfile, profileBytes); err != nil {
				return err
			}
			payload, err := json.Marshal(map[string]any{
				"slow_check_item":  openID,
				"check_id":         checkID,
				"run_id":           latestRunID,
				"profile_path":     relProfile,
				"over_target_runs": overCount,
				"window_runs":      windowCount,
				"check_logs":       map[string]string{checkID: relProfile},
			})
			if err != nil {
				return err
			}
			_, err = tx.Append(event.Event{
				Kind:       storelog.FixerLogsKind,
				ObjectType: "item",
				ObjectID:   &openID,
				Payload:    payload,
				At:         now.UTC(),
			})
			return err
		}

		nextID := baseID
		if baseSeen {
			nextID = fmt.Sprintf("%s-%d", baseID, maxSeq+1)
		}
		resultID = nextID
		relProfile := filepath.ToSlash(filepath.Join(drainmodel.TillrDir, "profiles", nextID+".json"))
		absProfile := filepath.Join(root, filepath.FromSlash(relProfile))
		if err := writeAtomicFile(absProfile, profileBytes); err != nil {
			return err
		}

		criteriaText := formatSlowCheckCriteria(checkID, relProfile, overCount, windowCount, budget, checkProf)
		payload, err := json.Marshal(map[string]any{
			"item_id":       nextID,
			"title":         fmt.Sprintf("speed up slow check `%s`", checkID),
			"state":         drainmodel.StateInQueue,
			"blocked_by":    []string{},
			"rank":          "",
			"allowed_paths": []string{},
			"seat":          item.SeatBuild,
			"criteria": []map[string]string{{
				"criterion_id": SlowCheckCriterion,
				"text":         criteriaText,
				"state":        "not-done",
			}},
		})
		if err != nil {
			return err
		}
		env := record.Envelope{
			RecordVersion: 1,
			Kind:          item.RecordKind,
			ID:            "item-" + nextID,
			Producer:      record.Producer{System: "tillr", Utility: drainmodel.Utility, Version: drainmodel.Version},
			CreatedAt:     now.UTC(),
			Payload:       payload,
		}
		_, err = item.ApplyFiledWithSource(ctx, tx, env, drainmodel.Utility, item.IntakeSourceGenerated)
		return err
	})
	return resultID, err
}

func formatSlowCheckCriteria(
	checkID, relProfile string,
	overCount, windowCount int,
	budget testbudgets.CheckBudget,
	prof SlownessCheckProfile,
) string {
	var targets []string
	if budget.CPUBudgetMS != nil {
		targets = append(targets, fmt.Sprintf("cpu_budget_ms=%d", *budget.CPUBudgetMS))
	}
	if budget.WallTargetMS != nil {
		targets = append(targets, fmt.Sprintf("wall_target_ms=%d", *budget.WallTargetMS))
	}

	var topTests []string
	for i, tt := range prof.TopTests {
		if i >= 5 {
			break
		}
		name := tt.Test
		if tt.Package != "" {
			name = tt.Package + "/" + tt.Test
		}
		topTests = append(topTests, fmt.Sprintf("%s (%dms)", name, tt.ElapsedMS))
	}
	topTestsStr := "none recorded"
	if len(topTests) > 0 {
		topTestsStr = strings.Join(topTests, ", ")
	}

	var buildsParts []string
	if prof.Builds.GoBuildInvocations > 0 {
		buildsParts = append(buildsParts, fmt.Sprintf("go_build_invocations=%d", prof.Builds.GoBuildInvocations))
	}
	for _, sb := range prof.Builds.TestSubprocessBuilds {
		buildsParts = append(buildsParts, fmt.Sprintf("%s %s (%dx)", sb.File, sb.Test, sb.Count))
	}
	buildsStr := "none recorded"
	if len(buildsParts) > 0 {
		buildsStr = strings.Join(buildsParts, ", ")
	}

	var findings []string
	for i, sf := range prof.StructuralFindings {
		if i >= 5 {
			break
		}
		findings = append(findings, fmt.Sprintf("%s in %s (%s): %s", sf.Rule, sf.File, sf.Symbol, sf.Detail))
	}
	findingsStr := "none recorded"
	if len(findings) > 0 {
		findingsStr = strings.Join(findings, "; ")
	}

	return fmt.Sprintf(
		"Reduce check `%s` below its test-budget targets (%s); exceeded target on %d/%d executed runs. "+
			"Inspect `%s` and run `tillr-trace slow --check %s --json`.\n"+
			"- Top slow tests: %s\n"+
			"- Redundant builds: %s\n"+
			"- Structural findings: %s",
		checkID, strings.Join(targets, ", "), overCount, windowCount,
		relProfile, checkID,
		topTestsStr,
		buildsStr,
		findingsStr,
	)
}
