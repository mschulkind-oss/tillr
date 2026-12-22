package loops

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	DefaultSlowCheckWindow         = 24 * time.Hour
	DefaultSlowCheckBaselineWindow = 7 * 24 * time.Hour
	DefaultSlowCheckMinSamples     = 3
	DefaultFastCheckBudgetMS       = int64(2000)
	DefaultHeavyCheckBudgetMS      = int64(40000)
)

// SlowCheckOptions parameterizes one execution of RunSlowCheckAudit.
type SlowCheckOptions struct {
	Window              time.Duration
	BaselineWindow      time.Duration
	MinSamples          int
	ChecksDir           string
	AutoFileRegressions bool
}

// CheckTimingStats summarizes p50/p95 runtime and CPU durations and baseline
// deltas for one gate check within the audit window.
type CheckTimingStats struct {
	CheckID            string `json:"check_id"`
	Tier               string `json:"tier"`
	Samples            int    `json:"samples"`
	P50MS              int64  `json:"p50_ms"`
	P95MS              int64  `json:"p95_ms"`
	CPUP50MS           int64  `json:"cpu_p50_ms,omitempty"`
	CPUP95MS           int64  `json:"cpu_p95_ms,omitempty"`
	BudgetMS           int64  `json:"budget_ms"`
	CPUBudgetMS        int64  `json:"cpu_budget_ms,omitempty"`
	BaselineSamples    int    `json:"baseline_samples"`
	BaselineP50MS      int64  `json:"baseline_p50_ms"`
	BaselineP95MS      int64  `json:"baseline_p95_ms"`
	BaselineCPUP50MS   int64  `json:"baseline_cpu_p50_ms,omitempty"`
	BaselineCPUP95MS   int64  `json:"baseline_cpu_p95_ms,omitempty"`
	BaselineDeltaMS    int64  `json:"baseline_delta_ms"`
	BaselineP95DeltaMS int64  `json:"baseline_p95_delta_ms"`
	BaselineCPUDeltaMS int64  `json:"baseline_cpu_delta_ms,omitempty"`
}

// SlowCheckRegression records one check that regressed past its runtime or CPU budget.
type SlowCheckRegression struct {
	CheckID            string   `json:"check_id"`
	Tier               string   `json:"tier"`
	Samples            int      `json:"samples"`
	BudgetMS           int64    `json:"budget_ms"`
	CPUBudgetMS        int64    `json:"cpu_budget_ms,omitempty"`
	P50MS              int64    `json:"p50_ms"`
	P95MS              int64    `json:"p95_ms"`
	CPUP50MS           int64    `json:"cpu_p50_ms,omitempty"`
	CPUP95MS           int64    `json:"cpu_p95_ms,omitempty"`
	BaselineP50MS      int64    `json:"baseline_p50_ms"`
	BaselineP95MS      int64    `json:"baseline_p95_ms"`
	BaselineDeltaMS    int64    `json:"baseline_delta_ms"`
	BaselineP95DeltaMS int64    `json:"baseline_p95_delta_ms"`
	BaselineCPUDeltaMS int64    `json:"baseline_cpu_delta_ms,omitempty"`
	Reasons            []string `json:"reasons"`
	Fingerprint        string   `json:"fingerprint"`
	ItemID             string   `json:"item_id,omitempty"`
	Resolution         string   `json:"resolution,omitempty"` // "linked-existing", "filed-new"
}

// SlowCheckScanReport is the typed slow_check_scan evidence payload.
type SlowCheckScanReport struct {
	WindowStart      int64                 `json:"window_start"`
	WindowEnd        int64                 `json:"window_end"`
	BaselineStart    int64                 `json:"baseline_start"`
	VerdictsScanned  int                   `json:"verdicts_scanned"`
	BaselineVerdicts int                   `json:"baseline_verdicts"`
	ChecksEvaluated  []CheckTimingStats    `json:"checks_evaluated"`
	Regressions      []SlowCheckRegression `json:"regressions"`
}

// SlowCheckRunResult captures a full slow-check-audit cycle execution.
type SlowCheckRunResult struct {
	Cycle  Cycle               `json:"cycle"`
	Report SlowCheckScanReport `json:"report"`
	Verify VerifyResult        `json:"verify"`
}

// RunSlowCheckAudit executes one full slow-check-audit cycle: starts the cycle,
// scans recent gate verdict timings and CPU/runtime regressions across fast and
// heavy checks, optionally links or files deduplicated follow-up items for any
// check regressing past its budget, records slow_check_scan evidence, and closes
// the cycle.
func RunSlowCheckAudit(
	ctx context.Context,
	s *store.Store,
	cfg Config,
	opts SlowCheckOptions,
	actor string,
	now time.Time,
) (SlowCheckRunResult, error) {
	if s == nil {
		return SlowCheckRunResult{}, errors.New("loops: store is required")
	}
	if strings.TrimSpace(actor) == "" {
		actor = "tillr-audit"
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}

	cycle, err := startOrResumeCycle(ctx, s, cfg, json.RawMessage(`{}`), now)
	if err != nil {
		return SlowCheckRunResult{}, err
	}

	report, err := ScanSlowChecks(ctx, s, cfg, opts, now)
	if err != nil {
		return SlowCheckRunResult{Cycle: cycle}, err
	}

	if opts.AutoFileRegressions && len(report.Regressions) > 0 {
		tracked, err := TrackSlowCheckRegressions(ctx, s, report.Regressions, now)
		if err != nil {
			return SlowCheckRunResult{Cycle: cycle, Report: report}, err
		}
		report.Regressions = tracked
	}

	reportBytes, err := json.Marshal(report)
	if err != nil {
		return SlowCheckRunResult{Cycle: cycle, Report: report}, fmt.Errorf("loops: encoding slow_check_scan: %w", err)
	}
	if _, err := RecordEvidence(ctx, s, cycle.CycleID, "slow_check_scan", reportBytes, now); err != nil {
		return SlowCheckRunResult{Cycle: cycle, Report: report}, err
	}

	res, err := CloseCycle(ctx, s, cycle.CycleID, actor, now)
	if updated, getErr := GetCycle(ctx, s, cycle.CycleID); getErr == nil {
		cycle = updated
	}
	return SlowCheckRunResult{
		Cycle:  cycle,
		Report: report,
		Verify: res,
	}, err
}

// ScanSlowChecks reads gate.verdict and drain.gate-verdict events from s,
// computes p50/p95 runtime and CPU durations and baseline deltas per check,
// and flags checks regressing past their fast/heavy budgets.
func ScanSlowChecks(
	ctx context.Context,
	s *store.Store,
	cfg Config,
	opts SlowCheckOptions,
	now time.Time,
) (SlowCheckScanReport, error) {
	if s == nil {
		return SlowCheckScanReport{}, errors.New("loops: store is required")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}

	var scCfg SlowCheckAuditConfig
	if cfg.SlowCheckAudit != nil {
		scCfg = *cfg.SlowCheckAudit
	}

	window := opts.Window
	if window <= 0 && scCfg.Window != "" {
		if d, err := time.ParseDuration(scCfg.Window); err == nil && d > 0 {
			window = d
		}
	}
	if window <= 0 {
		window = DefaultSlowCheckWindow
	}

	baselineWindow := opts.BaselineWindow
	if baselineWindow <= 0 && scCfg.BaselineWindow != "" {
		if d, err := time.ParseDuration(scCfg.BaselineWindow); err == nil && d > 0 {
			baselineWindow = d
		}
	}
	if baselineWindow <= 0 {
		baselineWindow = DefaultSlowCheckBaselineWindow
	}

	minSamples := opts.MinSamples
	if minSamples <= 0 {
		minSamples = scCfg.MinSamples
	}
	if minSamples <= 0 {
		minSamples = DefaultSlowCheckMinSamples
	}

	fastDefault := scCfg.FastDefaultBudgetMS
	if fastDefault <= 0 {
		fastDefault = DefaultFastCheckBudgetMS
	}
	heavyDefault := scCfg.HeavyDefaultBudgetMS
	if heavyDefault <= 0 {
		heavyDefault = DefaultHeavyCheckBudgetMS
	}

	checksDir := strings.TrimSpace(opts.ChecksDir)
	if checksDir == "" {
		checksDir = strings.TrimSpace(scCfg.ChecksDir)
	}
	budgets := loadCheckBudgets(checksDir, scCfg.CheckBudgets)

	windowEnd := now.UnixMilli()
	windowStart := now.Add(-window).UnixMilli()
	baselineStart := now.Add(-window - baselineWindow).UnixMilli()

	type checkSample struct {
		durationMS int64
		cpuMS      int64
		hasCPU     bool
	}
	currentByCheck := map[string][]checkSample{}
	baselineByCheck := map[string][]checkSample{}
	verdictsScanned := 0
	baselineVerdicts := 0

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		if !tableExists(r, "events") {
			return nil
		}
		rows, err := r.Query(
			`SELECT ts, payload FROM events
			 WHERE kind IN ('gate.verdict', 'drain.gate-verdict')
			   AND ts >= ? AND ts <= ?
			 ORDER BY ts ASC, seq ASC`,
			baselineStart, windowEnd,
		)
		if err != nil {
			return fmt.Errorf("loops: querying gate verdict events: %w", err)
		}
		defer rows.Close()

		for rows.Next() {
			var ts int64
			var payloadStr string
			if err := rows.Scan(&ts, &payloadStr); err != nil {
				return err
			}
			checks := parseVerdictChecks(payloadStr)
			if ts >= windowStart {
				verdictsScanned++
			} else {
				baselineVerdicts++
			}
			for _, chk := range checks {
				if chk.CheckID == "" {
					continue
				}
				if chk.Execution == "reused" || chk.Execution == "inherited" || chk.Execution == "not-run" {
					continue
				}
				sample := checkSample{
					durationMS: chk.durationMS(),
					cpuMS:      chk.CPUTimeMS,
					hasCPU:     chk.HasCPU,
				}
				if ts >= windowStart {
					currentByCheck[chk.CheckID] = append(currentByCheck[chk.CheckID], sample)
				} else {
					baselineByCheck[chk.CheckID] = append(baselineByCheck[chk.CheckID], sample)
				}
			}
		}
		return rows.Err()
	}); err != nil {
		return SlowCheckScanReport{}, err
	}

	checkIDs := make([]string, 0, len(currentByCheck))
	for id := range currentByCheck {
		checkIDs = append(checkIDs, id)
	}
	sort.Strings(checkIDs)

	evaluated := make([]CheckTimingStats, 0, len(checkIDs))
	regressions := make([]SlowCheckRegression, 0)

	for _, id := range checkIDs {
		curSamples := currentByCheck[id]
		if len(curSamples) < minSamples {
			continue
		}
		baseSamples := baselineByCheck[id]

		curDurs := make([]int64, len(curSamples))
		var curCPUs []int64
		for i, sm := range curSamples {
			curDurs[i] = sm.durationMS
			if sm.hasCPU {
				curCPUs = append(curCPUs, sm.cpuMS)
			}
		}
		p50 := percentileInt64(curDurs, 0.50)
		p95 := percentileInt64(curDurs, 0.95)
		var cpuP50, cpuP95 int64
		if len(curCPUs) > 0 {
			cpuP50 = percentileInt64(curCPUs, 0.50)
			cpuP95 = percentileInt64(curCPUs, 0.95)
		}

		var baseP50, baseP95, baseCPUP50, baseCPUP95 int64
		if len(baseSamples) > 0 {
			baseDurs := make([]int64, len(baseSamples))
			var baseCPUs []int64
			for i, sm := range baseSamples {
				baseDurs[i] = sm.durationMS
				if sm.hasCPU {
					baseCPUs = append(baseCPUs, sm.cpuMS)
				}
			}
			baseP50 = percentileInt64(baseDurs, 0.50)
			baseP95 = percentileInt64(baseDurs, 0.95)
			if len(baseCPUs) > 0 {
				baseCPUP50 = percentileInt64(baseCPUs, 0.50)
				baseCPUP95 = percentileInt64(baseCPUs, 0.95)
			}
		}

		cb := budgets[id]
		tier := cb.Tier
		if tier == "" {
			tier = "fast"
		}
		budgetMS := cb.BudgetMS
		if budgetMS <= 0 {
			if tier == "heavy" {
				budgetMS = heavyDefault
			} else {
				budgetMS = fastDefault
			}
		}
		cpuBudgetMS := cb.CPUBudgetMS
		if cpuBudgetMS <= 0 {
			if tier == "heavy" {
				cpuBudgetMS = scCfg.HeavyDefaultCPUBudgetMS
			} else {
				cpuBudgetMS = scCfg.FastDefaultCPUBudgetMS
			}
		}

		deltaMS := p50 - baseP50
		p95DeltaMS := p95 - baseP95
		cpuDeltaMS := cpuP50 - baseCPUP50

		stats := CheckTimingStats{
			CheckID:            id,
			Tier:               tier,
			Samples:            len(curSamples),
			P50MS:              p50,
			P95MS:              p95,
			CPUP50MS:           cpuP50,
			CPUP95MS:           cpuP95,
			BudgetMS:           budgetMS,
			CPUBudgetMS:        cpuBudgetMS,
			BaselineSamples:    len(baseSamples),
			BaselineP50MS:      baseP50,
			BaselineP95MS:      baseP95,
			BaselineCPUP50MS:   baseCPUP50,
			BaselineCPUP95MS:   baseCPUP95,
			BaselineDeltaMS:    deltaMS,
			BaselineP95DeltaMS: p95DeltaMS,
			BaselineCPUDeltaMS: cpuDeltaMS,
		}
		evaluated = append(evaluated, stats)

		var reasons []string
		if p50 > budgetMS {
			reasons = append(reasons, "p50_over_budget")
		}
		if p95 > budgetMS {
			reasons = append(reasons, "p95_over_budget")
		}
		if cpuBudgetMS > 0 && cpuP50 > cpuBudgetMS {
			reasons = append(reasons, "cpu_p50_over_budget")
		}
		if cpuBudgetMS > 0 && cpuP95 > cpuBudgetMS {
			reasons = append(reasons, "cpu_p95_over_budget")
		}
		if len(reasons) > 0 {
			regressions = append(regressions, SlowCheckRegression{
				CheckID:            id,
				Tier:               tier,
				Samples:            len(curSamples),
				BudgetMS:           budgetMS,
				CPUBudgetMS:        cpuBudgetMS,
				P50MS:              p50,
				P95MS:              p95,
				CPUP50MS:           cpuP50,
				CPUP95MS:           cpuP95,
				BaselineP50MS:      baseP50,
				BaselineP95MS:      baseP95,
				BaselineDeltaMS:    deltaMS,
				BaselineP95DeltaMS: p95DeltaMS,
				BaselineCPUDeltaMS: cpuDeltaMS,
				Reasons:            reasons,
				Fingerprint:        slowCheckFingerprint(id, tier),
			})
		}
	}

	return SlowCheckScanReport{
		WindowStart:      windowStart,
		WindowEnd:        windowEnd,
		BaselineStart:    baselineStart,
		VerdictsScanned:  verdictsScanned,
		BaselineVerdicts: baselineVerdicts,
		ChecksEvaluated:  evaluated,
		Regressions:      regressions,
	}, nil
}

// TrackSlowCheckRegressions links each regressed check to an existing open
// slow-check item or files a deduplicated follow-up item in .tillr/state.db.
func TrackSlowCheckRegressions(ctx context.Context, s *store.Store, regressions []SlowCheckRegression, now time.Time) ([]SlowCheckRegression, error) {
	if s == nil {
		return nil, errors.New("loops: store is required")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	out := make([]SlowCheckRegression, len(regressions))
	copy(out, regressions)

	err := s.WriteTx(ctx, func(tx *store.Tx) error {
		r := tx.Reader()
		if !tableExists(r, "items") {
			return errors.New("loops: items table does not exist in store; cannot track slow-check regressions")
		}
		defRec, err := definition.ForReader(r)
		if err != nil {
			return fmt.Errorf("loops: loading charter definition: %w", err)
		}
		readyState := defRec.Parsed.Ready
		if strings.TrimSpace(readyState) == "" {
			readyState = "in-queue"
		}

		hasFindingCol := columnExistsReader(r, "items", "finding")
		hasTaskCol := columnExistsReader(r, "items", "task")
		hasIntakeCol := columnExistsReader(r, "items", "intake_source")
		hasUpdatedCol := columnExistsReader(r, "items", "updated_at")

		for i := range out {
			reg := out[i]
			if reg.Fingerprint == "" {
				reg.Fingerprint = slowCheckFingerprint(reg.CheckID, reg.Tier)
			}
			if strings.TrimSpace(reg.ItemID) != "" {
				out[i] = reg
				continue
			}

			title := fmt.Sprintf("Slow check regression: %s (%s)", reg.CheckID, reg.Tier)
			marker := "slow-check:" + reg.Fingerprint
			existingID, found, err := findOpenTrackingItem(r, defRec.Parsed, marker, title, hasFindingCol)
			if err != nil {
				return err
			}
			if found {
				reg.ItemID = existingID
				reg.Resolution = "linked-existing"
				out[i] = reg
				continue
			}

			itemID := makeSlowCheckItemID(reg.Fingerprint)
			var collision int
			if err := r.QueryRow(`SELECT COUNT(*) FROM items WHERE item_id = ?`, itemID).Scan(&collision); err == nil && collision > 0 {
				itemID = makeSlowCheckItemID(fmt.Sprintf("%s:%d", reg.Fingerprint, now.UnixMilli()))
			}

			summary := fmt.Sprintf(
				"Gate check %s (%s) regressed past its %dms budget: p50=%dms p95=%dms baseline_delta=%dms (samples=%d, reasons=%s).",
				reg.CheckID, reg.Tier, reg.BudgetMS, reg.P50MS, reg.P95MS, reg.BaselineDeltaMS, reg.Samples, strings.Join(reg.Reasons, ","),
			)

			cols := []string{"item_id", "title", "state"}
			vals := []any{itemID, title, readyState}
			if hasTaskCol {
				cols = append(cols, "task")
				vals = append(vals, summary)
			}
			if hasFindingCol {
				cols = append(cols, "finding")
				vals = append(vals, marker)
			}
			if hasIntakeCol {
				cols = append(cols, "intake_source")
				vals = append(vals, "generated")
			}
			if hasUpdatedCol {
				cols = append(cols, "updated_at")
				vals = append(vals, now.UnixMilli())
			}

			placeholders := make([]string, len(cols))
			for j := range cols {
				placeholders[j] = "?"
			}
			q := fmt.Sprintf(`INSERT INTO items (%s) VALUES (%s)`, strings.Join(cols, ", "), strings.Join(placeholders, ", "))
			if _, err := tx.Exec(q, vals...); err != nil {
				return fmt.Errorf("loops: filing slow-check item for %s: %w", reg.CheckID, err)
			}
			reg.ItemID = itemID
			reg.Resolution = "filed-new"
			out[i] = reg
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

type verdictCheckObservation struct {
	CheckID    string `json:"check_id"`
	DurationMS int64  `json:"duration_ms"`
	WallMS     int64  `json:"wall_ms"`
	CPUTimeMS  int64  `json:"cpu_time_ms"`
	Execution  string `json:"execution"`
	HasCPU     bool   `json:"-"`
}

func (v verdictCheckObservation) durationMS() int64 {
	if v.DurationMS > 0 {
		return v.DurationMS
	}
	return v.WallMS
}

func parseVerdictChecks(payloadStr string) []verdictCheckObservation {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(payloadStr), &raw); err != nil {
		return nil
	}
	checksRaw, ok := raw["checks"]
	if !ok {
		if innerRaw, hasPayload := raw["payload"]; hasPayload {
			var inner map[string]json.RawMessage
			if err := json.Unmarshal(innerRaw, &inner); err == nil {
				checksRaw = inner["checks"]
			}
		}
	}
	if len(checksRaw) == 0 {
		return nil
	}
	var rawItems []json.RawMessage
	if err := json.Unmarshal(checksRaw, &rawItems); err != nil {
		return nil
	}
	out := make([]verdictCheckObservation, 0, len(rawItems))
	for _, itemRaw := range rawItems {
		var obs verdictCheckObservation
		if err := json.Unmarshal(itemRaw, &obs); err != nil {
			continue
		}
		var fieldCheck map[string]any
		if err := json.Unmarshal(itemRaw, &fieldCheck); err == nil {
			if _, hasCPU := fieldCheck["cpu_time_ms"]; hasCPU {
				obs.HasCPU = true
			}
		}
		out = append(out, obs)
	}
	return out
}

func loadCheckBudgets(checksDir string, overrides map[string]CheckBudgetConfig) map[string]CheckBudgetConfig {
	out := make(map[string]CheckBudgetConfig, len(overrides))
	if checksDir != "" {
		entries, err := os.ReadDir(checksDir)
		if err == nil {
			for _, entry := range entries {
				if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
					continue
				}
				raw, err := os.ReadFile(filepath.Join(checksDir, entry.Name()))
				if err != nil {
					continue
				}
				var def struct {
					ID       string `json:"id"`
					Tier     string `json:"tier"`
					BudgetMS int64  `json:"budget_ms"`
				}
				if err := json.Unmarshal(raw, &def); err != nil || def.ID == "" {
					continue
				}
				out[def.ID] = CheckBudgetConfig{
					Tier:     def.Tier,
					BudgetMS: def.BudgetMS,
				}
			}
		}
	}
	for id, ov := range overrides {
		cur := out[id]
		if ov.Tier != "" {
			cur.Tier = ov.Tier
		}
		if ov.BudgetMS > 0 {
			cur.BudgetMS = ov.BudgetMS
		}
		if ov.CPUBudgetMS > 0 {
			cur.CPUBudgetMS = ov.CPUBudgetMS
		}
		out[id] = cur
	}
	return out
}

func percentileInt64(vals []int64, p float64) int64 {
	if len(vals) == 0 {
		return 0
	}
	sorted := append([]int64(nil), vals...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	if p <= 0 {
		return sorted[0]
	}
	if p >= 1 {
		return sorted[len(sorted)-1]
	}
	idx := int(math.Ceil(p*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

func slowCheckFingerprint(checkID, tier string) string {
	return strings.TrimSpace(checkID) + ":" + strings.TrimSpace(tier)
}

func makeSlowCheckItemID(fingerprint string) string {
	sum := sha256.Sum256([]byte("slow-check:" + fingerprint))
	return "item-slow-check-" + hex.EncodeToString(sum[:5])
}

func evalSlowCheckEvidenceValid(latestByKind map[string]map[string]any) (bool, string, string) {
	scanObj, ok := latestByKind["slow_check_scan"]
	if !ok {
		return false,
			"slow_check_scan evidence is not recorded",
			"record slow_check_scan evidence with window_start, window_end, verdicts_scanned, checks_evaluated, and regressions"
	}
	rawRegs, ok := scanObj["regressions"].([]any)
	if !ok {
		return false,
			"slow_check_scan.regressions must be a JSON array",
			"record regressions as an array (empty [] when no checks regressed)"
	}

	var problems []string
	for i, raw := range rawRegs {
		m, ok := raw.(map[string]any)
		if !ok {
			problems = append(problems, fmt.Sprintf("regressions[%d] is not a JSON object", i))
			continue
		}
		cid, _ := m["check_id"].(string)
		if strings.TrimSpace(cid) == "" {
			problems = append(problems, fmt.Sprintf("regressions[%d] missing check_id", i))
		}
		tier, _ := m["tier"].(string)
		if tier != "fast" && tier != "heavy" {
			problems = append(problems, fmt.Sprintf("regressions[%d] (%s) tier must be fast or heavy", i, cid))
		}
		if p50, ok := toJSONFloat(m["p50_ms"]); !ok || p50 < 0 {
			problems = append(problems, fmt.Sprintf("regressions[%d] (%s) requires non-negative p50_ms", i, cid))
		}
		if p95, ok := toJSONFloat(m["p95_ms"]); !ok || p95 < 0 {
			problems = append(problems, fmt.Sprintf("regressions[%d] (%s) requires non-negative p95_ms", i, cid))
		}
		if budget, ok := toJSONFloat(m["budget_ms"]); !ok || budget <= 0 {
			problems = append(problems, fmt.Sprintf("regressions[%d] (%s) requires positive budget_ms", i, cid))
		}
		if _, ok := toJSONFloat(m["baseline_delta_ms"]); !ok {
			problems = append(problems, fmt.Sprintf("regressions[%d] (%s) requires numeric baseline_delta_ms", i, cid))
		}
	}

	if len(problems) > 0 {
		return false,
			fmt.Sprintf("invalid slow_check_scan regression evidence: %s", strings.Join(problems, "; ")),
			"include check_id, tier (fast|heavy), p50_ms, p95_ms, budget_ms, and baseline_delta_ms on every regression"
	}
	return true, "", ""
}

func evalSlowCheckRegressionsTracked(
	r *store.Reader,
	latestByKind map[string]map[string]any,
	allByKind map[string][]map[string]any,
) (bool, string, string) {
	scanObj, ok := latestByKind["slow_check_scan"]
	if !ok {
		return false,
			"slow_check_scan evidence is not recorded",
			"record slow_check_scan evidence before closing"
	}
	rawRegs, ok := scanObj["regressions"].([]any)
	if !ok {
		return false,
			"slow_check_scan.regressions must be a JSON array",
			"record regressions as an array (empty [] when no checks regressed)"
	}
	if len(rawRegs) == 0 {
		return true, "", ""
	}

	linkedByCheck := map[string]string{}
	for _, linkObj := range allByKind["slow_check_links"] {
		if m, ok := linkObj["links"].(map[string]any); ok {
			for k, v := range m {
				if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
					linkedByCheck[strings.TrimSpace(k)] = strings.TrimSpace(s)
				}
			}
		}
	}

	defRec, defErr := definition.ForReader(r)
	hasItems := tableExists(r, "items")

	var problems []string
	for i, raw := range rawRegs {
		m, ok := raw.(map[string]any)
		if !ok {
			problems = append(problems, fmt.Sprintf("regressions[%d] is not a JSON object", i))
			continue
		}
		cid, _ := m["check_id"].(string)
		cid = strings.TrimSpace(cid)
		if cid == "" {
			cid = fmt.Sprintf("regressions[%d]", i)
		}
		itemID, _ := m["item_id"].(string)
		itemID = strings.TrimSpace(itemID)
		if itemID == "" {
			itemID = linkedByCheck[cid]
		}
		if itemID == "" {
			problems = append(problems, fmt.Sprintf("%s has no linked open item_id", cid))
			continue
		}
		if !hasItems {
			problems = append(problems, fmt.Sprintf("%s references %s but items table does not exist in store", cid, itemID))
			continue
		}
		var state string
		err := r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, itemID).Scan(&state)
		if errors.Is(err, sql.ErrNoRows) {
			problems = append(problems, fmt.Sprintf("%s references unknown item_id %q", cid, itemID))
			continue
		}
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s lookup for %q failed: %v", cid, itemID, err))
			continue
		}
		if defErr == nil && isItemTerminalState(defRec.Parsed, state) {
			problems = append(problems, fmt.Sprintf("%s references closed/finished item %q (state=%s)", cid, itemID, state))
			continue
		}
		if defErr != nil && isFallbackTerminalState(state) {
			problems = append(problems, fmt.Sprintf("%s references closed/finished item %q (state=%s)", cid, itemID, state))
			continue
		}
	}

	if len(problems) > 0 {
		sort.Strings(problems)
		return false,
			fmt.Sprintf("untracked or invalid slow-check regression(s): %s", strings.Join(problems, "; ")),
			"link every regressed check to an existing open slow-check item_id or file a deduplicated follow-up item in .tillr/state.db before closing"
	}
	return true, "", ""
}

func toJSONFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}
