package gatespans

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"github.com/mschulkind-oss/tillr/cutoffadmission"
	"github.com/mschulkind-oss/tillr/subprocenv"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-drain/internal/telemetrydb"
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
	telemetryReader, err := telemetrydb.OpenRead(ctx, telemetrydb.SiblingPath(storePath))
	if err != nil {
		return nil, err
	}
	telemetrySamples, err := telemetryReader.ReadByKind(ctx, storelog.FastGateTimingKind)
	_ = telemetryReader.Close()
	if err != nil {
		return nil, err
	}
	if len(telemetrySamples) > 0 {
		for i := len(telemetrySamples) - 1; i >= 0 && len(runIDs) < scanLimit; i-- {
			id := telemetrySamples[i].ObjectID
			if id == "" {
				id = telemetrySamples[i].SubjectKey
			}
			if id != "" && !seenRuns[id] {
				seenRuns[id] = true
				runIDs = append(runIDs, id)
			}
		}
	} else if err := s.ReadTx(ctx, func(r *store.Reader) error {
		rows, qErr := r.Query(`SELECT object_id FROM events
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
		if budget.CPUBudgetMS == nil && budget.WallTargetMS == nil && policy.PreGateBudgetMS == nil {
			continue
		}
		obs := perCheck[checkID]
		overCount := 0
		preGateOverCount := 0
		for _, o := range obs {
			m := o.measurement
			cpuOver := budget.CPUBudgetMS != nil && m.CPUTimeMS != nil && isKernelCPUSource(m.CPUSource) && *m.CPUTimeMS > *budget.CPUBudgetMS
			wallOver := budget.WallTargetMS != nil && m.WallMS != nil && *m.WallMS > *budget.WallTargetMS
			if cpuOver || wallOver {
				overCount++
			}
			if policy.PreGateBudgetMS != nil && !policy.IsPostMergePackage(checkID) &&
				m.CPUTimeMS != nil && isKernelCPUSource(m.CPUSource) && *m.CPUTimeMS > *policy.PreGateBudgetMS {
				preGateOverCount++
			}
		}
		if overCount < minOver && preGateOverCount < minOver {
			continue
		}
		effectiveOver := overCount
		if preGateOverCount > effectiveOver {
			effectiveOver = preGateOverCount
		}
		prioritize := preGateOverCount >= minOver

		latestObs := obs[0]
		profileBytes, checkProf := loadSlownessProfileSnapshot(ctx, root, storePath, latestObs.runID, obs, checkID, budget, now)

		slices := planCheckSlowSlices(root, checkID, checkProf, profileBytes)
		if len(slices) > 1 || (len(slices) == 1 && slices[0].SliceKind != "") {
			hasOpenLegacy, err := hasOpenSlowCheckBase(ctx, s, SlowCheckBaseID(checkID))
			if err != nil {
				return affectedItems, err
			}
			if hasOpenLegacy {
				slices = []slowCheckSlice{fallbackSlowCheckSlice(checkID, nil, checkProf, profileBytes)}
			}
		}
		for _, sl := range slices {
			itemID, err := fileOrRefreshSlowCheckSlice(ctx, s, root, checkID, latestObs.runID, effectiveOver, len(obs), budget, sl, prioritize, now)
			if err != nil {
				return affectedItems, err
			}
			if itemID != "" {
				affectedItems = append(affectedItems, itemID)
			}
		}
	}

	if policy.PreGateBudgetMS != nil {
		pkgItems, err := evaluateOverBudgetPackages(ctx, s, root, storePath, runID, policy, now)
		if err != nil {
			return affectedItems, err
		}
		affectedItems = append(affectedItems, pkgItems...)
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

func loadSlownessProfileSnapshot(ctx context.Context, root, storePath, latestRunID string, obs []ranCheckObs, checkID string, budget testbudgets.CheckBudget, now time.Time) ([]byte, SlownessCheckProfile) {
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
				return withTraceSlowSnapshot(ctx, root, storePath, o.runID, raw), c
			}
		}
	}
	// Synthesize a minimal valid profile snapshot when gate.slowness-profile.json is absent.
	var wallMS, cpuMS int64
	var execWord, cpuSrc string
	if len(obs) > 0 {
		m := obs[0].measurement
		execWord = m.Execution
		cpuSrc = m.CPUSource
		if m.WallMS != nil {
			wallMS = *m.WallMS
		}
		if m.CPUTimeMS != nil {
			cpuMS = *m.CPUTimeMS
		}
	}
	cp := SlownessCheckProfile{
		CheckID:            checkID,
		Execution:          execWord,
		WallMS:             wallMS,
		CPUTimeMS:          cpuMS,
		CPUSource:          cpuSrc,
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
	raw = append(raw, '\n')
	return withTraceSlowSnapshot(ctx, root, storePath, latestRunID, raw), cp
}

func withTraceSlowSnapshot(ctx context.Context, root, storePath, runID string, profileBytes []byte) []byte {
	if runID == "" || storePath == "" {
		return profileBytes
	}
	traceBin, err := exec.LookPath("tillr-trace")
	if err != nil {
		return profileBytes
	}
	tctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	args := []string{"slow", "--store", storePath, "--json", runID}
	cmd := exec.CommandContext(tctx, traceBin, args...)
	cmd.Dir = root
	subprocenv.Tool(nil).Apply(cmd)
	out, err := cmd.Output()
	if err != nil || len(out) == 0 {
		return profileBytes
	}
	var baseObj map[string]json.RawMessage
	if json.Unmarshal(profileBytes, &baseObj) != nil || baseObj == nil {
		return profileBytes
	}
	var traceRaw json.RawMessage = out
	if !json.Valid(traceRaw) {
		return profileBytes
	}
	baseObj["tillr_trace_slow"] = traceRaw
	merged, err := json.MarshalIndent(baseObj, "", "  ")
	if err != nil {
		return profileBytes
	}
	return append(merged, '\n')
}

func resolvePackageDirRel(root, importPath string) string {
	candidates := []string{importPath}
	if _, after, ok := strings.Cut(importPath, "github.com/mschulkind-oss/"); ok {
		candidates = append(candidates, "tools/"+after, after)
	}
	for _, cand := range candidates {
		cand = strings.Trim(cand, "/")
		if cand == "" {
			continue
		}
		if info, err := os.Stat(filepath.Join(root, filepath.FromSlash(cand))); err == nil && info.IsDir() {
			return cand + "/"
		}
	}
	return ""
}

func evaluateOverBudgetPackages(
	ctx context.Context,
	s *store.Store,
	root, storePath, runID string,
	policy testbudgets.Policy,
	now time.Time,
) ([]string, error) {
	if policy.PreGateBudgetMS == nil || !policy.Drift.FileMaintenanceItem {
		return nil, nil
	}
	raw, err := os.ReadFile(filepath.Join(root, "tools", "go-test-durations.json"))
	if err != nil {
		return nil, nil
	}
	var durations map[string]map[string]float64
	if json.Unmarshal(raw, &durations) != nil || len(durations) == 0 {
		return nil, nil
	}
	pkgs := make([]string, 0, len(durations))
	for pkg := range durations {
		pkgs = append(pkgs, pkg)
	}
	sort.Strings(pkgs)

	topN := policy.TopSlowestTests
	if topN <= 0 {
		topN = 10
	}
	var filed []string
	for _, pkg := range pkgs {
		if policy.IsPostMergePackage(pkg) {
			continue
		}
		tests := durations[pkg]
		var totalSec float64
		entries := make([]SlownessTestEntry, 0, len(tests))
		for tname, sec := range tests {
			totalSec += sec
			entries = append(entries, SlownessTestEntry{
				Package:   pkg,
				Test:      tname,
				ElapsedMS: int64(math.Round(sec * 1000)),
			})
		}
		cpuMS := int64(math.Round(totalSec * 1000))
		if !policy.PackageExceedsPreGateBudget(cpuMS) {
			continue
		}
		sort.Slice(entries, func(i, j int) bool {
			if entries[i].ElapsedMS != entries[j].ElapsedMS {
				return entries[i].ElapsedMS > entries[j].ElapsedMS
			}
			return entries[i].Test < entries[j].Test
		})
		if len(entries) > topN {
			entries = entries[:topN]
		}
		overMS := cpuMS - *policy.PreGateBudgetMS
		budget := testbudgets.CheckBudget{CPUBudgetMS: policy.PreGateBudgetMS}
		cp := SlownessCheckProfile{
			CheckID:   pkg,
			Execution: GateExecutionRan,
			WallMS:    cpuMS,
			CPUTimeMS: cpuMS,
			CPUSource: "go-test-durations.json",
			Budget: SlownessBudget{
				CPUBudgetMS:     policy.PreGateBudgetMS,
				OverCPUBudgetMS: &overMS,
			},
			TopTests:           entries,
			StructuralFindings: []SlownessStructuralFinding{},
		}
		prof := SlownessProfile{
			RecordVersion: 1,
			Kind:          "gate.slowness-profile",
			RunID:         runID,
			GeneratedAt:   now.UTC().Format(time.RFC3339),
			Checks:        []SlownessCheckProfile{cp},
		}
		profBytes, _ := json.MarshalIndent(prof, "", "  ")
		profBytes = withTraceSlowSnapshot(ctx, root, storePath, runID, append(profBytes, '\n'))

		var allowedPaths []string
		if dirRel := resolvePackageDirRel(root, pkg); dirRel != "" {
			allowedPaths = []string{dirRel}
		}
		slices := planPackageSlowSlices(root, pkg, entries, topN, allowedPaths, cp, profBytes)
		if len(slices) > 1 || (len(slices) == 1 && slices[0].SliceKind != "") {
			hasOpenLegacy, err := hasOpenSlowCheckBase(ctx, s, SlowCheckBaseID(pkg))
			if err != nil {
				return filed, err
			}
			if hasOpenLegacy {
				slices = []slowCheckSlice{fallbackSlowCheckSlice(pkg, allowedPaths, cp, profBytes)}
			}
		}
		for _, sl := range slices {
			itemID, err := fileOrRefreshSlowCheckSlice(ctx, s, root, pkg, runID, 1, 1, budget, sl, true, now)
			if err != nil {
				return filed, err
			}
			if itemID != "" {
				filed = append(filed, itemID)
			}
		}
	}
	return filed, nil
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

func fileOrRefreshSlowCheckSlice(
	ctx context.Context,
	s *store.Store,
	root, checkID, latestRunID string,
	overCount, windowCount int,
	budget testbudgets.CheckBudget,
	slice slowCheckSlice,
	prioritize bool,
	now time.Time,
) (string, error) {
	baseID := slice.BaseID
	if baseID == "" {
		baseID = SlowCheckBaseID(checkID)
	}
	title := slice.Title
	if title == "" {
		title = fmt.Sprintf("speed up slow check `%s`", checkID)
	}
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
			if err := writeAtomicFile(absProfile, slice.ProfileBytes); err != nil {
				return err
			}
			logPayload := map[string]any{
				"slow_check_item":  openID,
				"check_id":         checkID,
				"run_id":           latestRunID,
				"profile_path":     relProfile,
				"over_target_runs": overCount,
				"window_runs":      windowCount,
				"check_logs":       map[string]string{checkID: relProfile},
			}
			if slice.SliceKind != "" {
				logPayload["slice_kind"] = slice.SliceKind
				logPayload["slice_target"] = slice.SliceTarget
			}
			payload, err := json.Marshal(logPayload)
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
		if err := writeAtomicFile(absProfile, slice.ProfileBytes); err != nil {
			return err
		}

		rank := ""
		if prioritize {
			rank = "000"
		}
		allowedPaths := slice.AllowedPaths
		if allowedPaths == nil {
			allowedPaths = []string{}
		}
		criteriaText := formatSlowCheckCriteria(checkID, relProfile, overCount, windowCount, budget, slice)
		payload, err := json.Marshal(map[string]any{
			"item_id":       nextID,
			"title":         title,
			"state":         drainmodel.StateInQueue,
			"blocked_by":    []string{},
			"rank":          rank,
			"allowed_paths": allowedPaths,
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
		_, err = item.ApplyFiledAsRepair(ctx, tx, env, drainmodel.Utility, cutoffadmission.RepairSlowCheck)
		return err
	})
	return resultID, err
}

func formatSlowCheckCriteria(
	checkID, _ string,
	overCount, windowCount int,
	budget testbudgets.CheckBudget,
	slice slowCheckSlice,
) string {
	prof := slice.Profile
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

	switch slice.SliceKind {
	case SlowCheckSliceKindTest:
		testName := slice.SliceTarget
		var elapsedMS int64
		if len(prof.TopTests) > 0 {
			testName = prof.TopTests[0].Test
			elapsedMS = prof.TopTests[0].ElapsedMS
		}
		return fmt.Sprintf(
			"Speed up slow test `%s` (%dms) in `%s` toward its test-budget targets (%s); exceeded target on %d/%d executed runs. "+
				"Scope this change strictly to `%s` and its direct test helpers so it lands independently; do not refactor unrelated tests or packages. "+
				"The scoped slowness profile is staged in this run's scratch directory and named under Facts carried; "+
				"verify the speedup with a targeted `go test -json -run '%s'` on this test (lanes do not run whole suites).\n"+
				"- Top slow tests: %s\n"+
				"- Redundant builds: %s\n"+
				"- Structural findings: %s",
			testName, elapsedMS, checkID, strings.Join(targets, ", "), overCount, windowCount,
			testName,
			goTestRunPattern(testName),
			topTestsStr,
			buildsStr,
			findingsStr,
		)
	case SlowCheckSliceKindPackage:
		return fmt.Sprintf(
			"Reduce slowness in package `%s` for check `%s` toward its test-budget targets (%s); exceeded target on %d/%d executed runs. "+
				"Scope this change strictly to `%s` so it lands independently; do not refactor unrelated packages. "+
				"The scoped slowness profile is staged in this run's scratch directory and named under Facts carried; "+
				"verify each speedup with a targeted `go test -json -run <pattern>` on the slow tests listed here (lanes do not run whole suites).\n"+
				"- Top slow tests: %s\n"+
				"- Redundant builds: %s\n"+
				"- Structural findings: %s",
			slice.SliceTarget, checkID, strings.Join(targets, ", "), overCount, windowCount,
			slice.SliceTarget,
			topTestsStr,
			buildsStr,
			findingsStr,
		)
	default:
		return fmt.Sprintf(
			"Reduce check `%s` below its test-budget targets (%s); exceeded target on %d/%d executed runs. "+
				"The full slowness profile is staged in this run's scratch directory and named under Facts carried; "+
				"verify each speedup with a targeted `go test -json -run <pattern>` on the slow tests listed here (lanes do not run whole suites).\n"+
				"- Top slow tests: %s\n"+
				"- Redundant builds: %s\n"+
				"- Structural findings: %s",
			checkID, strings.Join(targets, ", "), overCount, windowCount,
			topTestsStr,
			buildsStr,
			findingsStr,
		)
	}
}

// StageSlowProfile copies <root>/.tillr/profiles/<itemID>.json into durableDir for a
// slow-check item and answers the Facts-carried text naming the staged path. It answers
// "" when itemID is not a slow-check item, and a note when the profile is absent.
func StageSlowProfile(root, itemID, durableDir string) (string, error) {
	if !drainmodel.IsSlowCheckItem(itemID) || root == "" {
		return "", nil
	}
	src := filepath.Join(root, drainmodel.TillrDir, "profiles", itemID+".json")
	body, err := os.ReadFile(src)
	if err != nil {
		if os.IsNotExist(err) {
			return "Slowness profile: none was recorded for this item; work from the top tests, builds and findings in the criterion.", nil
		}
		return "", err
	}
	if err := os.MkdirAll(durableDir, 0o755); err != nil {
		return "", err
	}
	dst := filepath.Join(durableDir, "slowness-profile.json")
	if err := os.WriteFile(dst, body, 0o644); err != nil {
		return "", err
	}
	return "Slowness profile (per-test timings, builds, structural findings) staged at: " + dst, nil
}
