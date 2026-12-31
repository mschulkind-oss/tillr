package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr-drain/lanestate"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

// configSetting is one runtime setting as `tillr drain config` reports it: the
// effective value, the rung that supplied it, and any transition in progress.
type configSetting struct {
	Key       string `json:"key"`
	Value     any    `json:"value"`
	Source    string `json:"source"`
	Detail    string `json:"detail,omitempty"`
	Status    string `json:"status"`
	UpdatedBy string `json:"updated_by,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
	// Caps lists a cap map's keys with each effective cap and its source; set only for the
	// three cap maps.
	Caps []capKeyView `json:"caps,omitempty"`
}

// capValueMap is a cap map's value as JSON: each key to its cap, or null for a removed cap.
func capValueMap(keys []capKeyView) map[string]any {
	out := make(map[string]any, len(keys))
	for _, k := range keys {
		if k.Cap == nil {
			out[k.Name] = nil
		} else {
			out[k.Name] = *k.Cap
		}
	}
	return out
}

// capMapSource names the source of a cap map: operator if any key is an operator override,
// else the policy file if any key has a baseline, else the built-in default (no caps).
func capMapSource(keys []capKeyView) string {
	src := sourceBuiltinDefault
	for _, k := range keys {
		if k.Source == runtimeconfig.CapSourceOperator {
			return k.Source
		}
		src = k.Source
	}
	return src
}

type configPolicyState struct {
	Profile string `json:"profile,omitempty"`
	Path    string `json:"path,omitempty"`
	Source  string `json:"source,omitempty"`
	Hash    string `json:"hash,omitempty"`
	Refusal string `json:"refusal,omitempty"`
}

type configHeavyCadence struct {
	Enabled         bool  `json:"enabled"`
	IntervalMinutes int64 `json:"interval_minutes"`
	CommitThreshold int64 `json:"commit_threshold"`
	DecoupleTrunk   bool  `json:"decouple_trunk"`
}

type configGatePolicy struct {
	Mode                    string             `json:"mode"`
	LandingStrategy         string             `json:"landing_strategy"`
	BudgetMS                int64              `json:"budget_ms"`
	LaneBase                string             `json:"lane_base"`
	PreGateBudgetMS         int64              `json:"pre_gate_budget_ms,omitempty"`
	HeavyCadence            configHeavyCadence `json:"heavy_cadence"`
	ConcurrentGateCap       int                `json:"concurrent_gate_cap"`
	ConcurrentGateCapSource string             `json:"concurrent_gate_cap_source"`
	Source                  string             `json:"source"`
	Path                    string             `json:"path,omitempty"`
	Hash                    string             `json:"hash,omitempty"`
	ChecksDir               string             `json:"checks_dir"`
	ChecksDirSource         string             `json:"checks_dir_source"`
}

const configSourceOperator = "operator"

func normalizeConfigArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if args[i] == "--reset" || args[i] == "-reset" {
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				out = append(out, "--reset=all")
				continue
			}
		}
		out = append(out, args[i])
	}
	return out
}

func configFace(args []string) int {
	fs := newFlagSet("config")
	root := fs.String("root", ".", "the repository whose runtime configuration to read or reset")
	path := fs.String("store", "", "the loop's store (default: <root>/.tillr/state.db)")
	asJSON := fs.Bool("json", false, "print the settings as JSON")
	reset := fs.String("reset", "", "delete the operator overrides of one group (lanes, express, policy, alloc, dispatch or all) so lower sources apply")
	if err := parseFlags(fs, normalizeConfigArgs(args)); err != nil {
		return fail(err)
	}
	if *path == "" {
		*path = filepath.Join(*root, ".tillr", "state.db")
	}
	ctx := context.Background()
	if *reset != "" {
		keys, ok := runtimeconfig.Groups[*reset]
		if !ok {
			return fail(drain.Usagef("config --reset needs one of lanes, express, policy, alloc, dispatch or all, got %q", *reset))
		}
		operator, err := user.Current()
		if err != nil {
			return fail(err)
		}
		at := time.Now().UTC()
		live, _ := drain.HasLiveLoop(ctx, *path, at)
		if _, statErr := os.Stat(*path); statErr != nil {
			fmt.Printf("config: no store at %s; nothing to reset\n", *path)
			return record.ExitOK
		}
		cleared, err := runtimeconfig.Reset(ctx, *path, keys, operator.Username, at, live)
		if err != nil {
			return fail(err)
		}
		if len(cleared) == 0 {
			fmt.Printf("config: no operator override under %q; nothing to reset\n", *reset)
		} else {
			fmt.Printf("config: cleared %s; lower sources apply from the next pass or start\n", strings.Join(cleared, ", "))
		}
		return record.ExitOK
	}
	rows, err := collectConfigSettings(ctx, *root, *path)
	if err != nil {
		return fail(err)
	}
	var (
		polState    *configPolicyState
		rawPolState *policy.PolicyState
	)
	if state, stateErr := drain.ReadPolicyState(*root); stateErr == nil {
		rawPolState = &state
		polState = &configPolicyState{
			Profile: state.Profile,
			Path:    state.Ref,
			Source:  state.Source,
			Hash:    state.Hash,
			Refusal: state.Refusal,
		}
	}
	gatePol, err := collectGatePolicy(ctx, *root, *path, rawPolState)
	if err != nil {
		return fail(err)
	}
	if *asJSON {
		out := struct {
			Settings   []configSetting    `json:"settings"`
			Policy     *configPolicyState `json:"policy,omitempty"`
			GatePolicy *configGatePolicy  `json:"gate_policy,omitempty"`
		}{Settings: rows, Policy: polState, GatePolicy: gatePol}
		raw, err := json.MarshalIndent(out, "", "  ")
		if err != nil {
			return fail(err)
		}
		fmt.Println(string(raw))
		return record.ExitOK
	}
	printConfigSettings(rows, polState, gatePol)
	return record.ExitOK
}

func collectConfigSettings(ctx context.Context, root, storePath string) ([]configSetting, error) {
	stored, err := runtimeconfig.Read(ctx, storePath)
	if err != nil {
		return nil, err
	}
	cfg, err := settings.Read(root)
	if err != nil {
		return nil, err
	}
	live, _ := drain.HasLiveLoop(ctx, storePath, time.Now().UTC())
	var out []configSetting
	add := func(s configSetting) {
		if row, ok := stored[s.Key]; ok {
			s.Value, s.Source, s.Detail, s.UpdatedBy, s.UpdatedAt = row.Value, configSourceOperator, "", row.UpdatedBy, row.UpdatedAt
		}
		out = append(out, s)
	}

	lanes, _, laneSource, laneDetail, err := resolveLaneLimitOptions(map[string]bool{}, -1, -1, cfg)
	if err != nil {
		return nil, err
	}
	ordinary := configSetting{Key: runtimeconfig.OrdinaryLanes, Value: lanes, Source: laneSource, Detail: laneDetail}
	add(ordinary)
	last := &out[len(out)-1]
	effectiveOrdinary := asInt(last.Value)
	last.Status = laneStatus(ctx, storePath, live, effectiveOrdinary, false)

	minLanesSetting := configSetting{Key: runtimeconfig.MinLanes, Value: 1, Source: sourceBuiltinDefault}
	add(minLanesSetting)
	out[len(out)-1].Status = settledStatus(live)

	expressCount, expressSet, expressSource, expressDetail, err := resolveExpressLaneOption(cfg)
	if err != nil {
		return nil, err
	}
	express := configSetting{Key: runtimeconfig.ExpressLanes, Value: expressCount, Source: expressSource, Detail: expressDetail}
	if !expressSet {
		express.Source = sourceBuiltinDefault
	}
	add(express)
	out[len(out)-1].Status = settledStatus(live)
	if live {
		out[len(out)-1].Status = laneStatus(ctx, storePath, live, expressCount, true)
	}

	commentsMax := configSetting{
		Key:    "comments_max_running",
		Value:  effectiveOrdinary,
		Source: sourceBuiltinDefault,
		Detail: "follows ordinary_lanes",
	}
	if cfg.Comments != nil && cfg.Comments.MaxRunning > 0 {
		commentsMax.Value = int(cfg.Comments.MaxRunning)
		commentsMax.Source = sourceSettings
		commentsMax.Detail = "[comments] max_running"
	}
	commentsMax.Status = settledStatus(live)
	out = append(out, commentsMax)

	polSetting := configSetting{Key: runtimeconfig.PolicyPath, Value: filepath.Join(root, "config", "tillr", "backend-policy.json"), Source: sourceBuiltinDefault}
	ref, profileNames, _, polSource, polDetail, handled, err := resolveSettingsAndEnvRungs(root, cfg)
	if err != nil {
		return nil, err
	}
	if handled {
		polSetting.Value, polSetting.Source, polSetting.Detail = ref, polSource, polDetail
	}
	add(polSetting)
	last = &out[len(out)-1]
	if p, ok := last.Value.(string); ok {
		if raw, readErr := os.ReadFile(p); readErr == nil {
			last.Detail = strings.TrimSpace(last.Detail + fmt.Sprintf(" sha256: %.8x…", sha256.Sum256(raw)))
		}
	}
	last.Status = settledStatus(live)

	seatProf := configSetting{Key: runtimeconfig.SeatProfile, Value: "(none)", Source: sourceBuiltinDefault}
	if handled && len(profileNames) > 0 {
		seatProf.Value, seatProf.Source, seatProf.Detail = strings.Join(profileNames, ","), polSource, polDetail
	}
	add(seatProf)
	out[len(out)-1].Status = settledStatus(live)

	capBase := readCapBaseline(ctx, root, storePath, cfg)
	capView, err := resolveCapView(ctx, storePath, capBase.Caps)
	if err != nil {
		return nil, err
	}
	for _, c := range []struct {
		key  string
		view runtimeconfig.CapMapView
	}{
		{runtimeconfig.BackendCaps, capView.Backend},
		{runtimeconfig.SeatCaps, capView.Seat},
		{runtimeconfig.WorkCaps, capView.Work},
	} {
		keys := capKeysOf(c.key, c.view)
		row := configSetting{Key: c.key, Value: capValueMap(keys), Source: capMapSource(keys), Caps: keys, Status: settledStatus(live)}
		if capBase.Err != nil {
			row.Detail = "baseline missing: the active policy did not load: " + capBase.Err.Error()
		}
		out = append(out, row)
	}
	add(configSetting{Key: runtimeconfig.DispatchIntakeSources, Value: "all", Source: sourceBuiltinDefault})
	if items, ok := out[len(out)-1].Value.([]any); ok && len(items) == 0 {
		out[len(out)-1].Value = "none"
	}
	out[len(out)-1].Status = settledStatus(live)
	add(configSetting{Key: runtimeconfig.DispatchRoadmapFocus, Value: "all", Source: sourceBuiltinDefault})
	out[len(out)-1].Status = settledStatus(live)
	add(configSetting{Key: runtimeconfig.DispatchScopeRules, Value: runtimeconfig.DefaultDispatchScopeRules(true), Source: sourceBuiltinDefault})
	out[len(out)-1].Status = settledStatus(live)
	return out, nil
}

func asInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case float64:
		return int(n)
	}
	return 0
}

func settledStatus(live bool) string {
	if live {
		return "settled (a loop is running and applies it at its next pass)"
	}
	return "settled (no loop running)"
}

// laneStatus reports one pool's target against its active and draining lanes, and
// names the reason each draining lane is still finishing. Retired rows count nowhere.
func laneStatus(ctx context.Context, storePath string, live bool, target int, express bool) string {
	if !live {
		return fmt.Sprintf("settled (no loop running; %d at the next start)", target)
	}
	var pool lanestate.PoolStatus
	if s, err := store.OpenRead(ctx, storePath); err == nil {
		defer s.Close()
		_ = s.ReadTx(ctx, func(r *store.Reader) error {
			ord, exp, err := lanestate.Status(r)
			if express {
				pool = exp
			} else {
				pool = ord
			}
			return err
		})
	} else if errors.Is(err, fs.ErrNotExist) {
		return "settled"
	}
	out := fmt.Sprintf("%d active of target %d", pool.Active, target)
	if len(pool.Draining) > 0 {
		parts := make([]string, 0, len(pool.Draining))
		for _, d := range pool.Draining {
			parts = append(parts, d.LaneID+" ("+d.Reason+")")
		}
		out += fmt.Sprintf(", %d draining: %s", len(pool.Draining), strings.Join(parts, ", "))
	}
	return out
}

func collectGatePolicy(ctx context.Context, root, storePath string, polState *policy.PolicyState) (*configGatePolicy, error) {
	cfg, err := settings.Read(root)
	if err != nil {
		return nil, err
	}
	gp, absent, err := drain.ReadGatePolicy(root)
	if err != nil {
		return nil, err
	}
	mode := "pre-gate"
	if gp.LandingStrategy == "after-merge" {
		mode = "post-gate"
	}
	source := "config/tillr/gate-policy.json"
	policyPath := filepath.Join(root, "config", "tillr", "gate-policy.json")
	var hash string
	if absent {
		source = sourceBuiltinDefault
		policyPath = ""
	} else if raw, readErr := os.ReadFile(policyPath); readErr == nil {
		hash = fmt.Sprintf("sha256:%.8x…", sha256.Sum256(raw))
	}

	capVal, capSrc, capDetail, err := resolveNonnegIntOption(
		"max-concurrent-gates", map[string]bool{}, 0,
		false, 0, drain.DefaultMaxConcurrentGates, "",
	)
	if err != nil {
		return nil, err
	}
	capSource := capSrc
	if capDetail != "" {
		capSource += " (" + capDetail + ")"
	}
	live, _ := drain.HasLiveLoop(ctx, storePath, time.Now().UTC())
	if live && polState != nil {
		for _, opt := range polState.StartOptions {
			if opt.Name != "max-concurrent-gates" {
				continue
			}
			if parsed, parseErr := strconv.Atoi(strings.TrimSpace(opt.Value)); parseErr == nil && parsed >= 0 {
				capVal = parsed
				capSource = opt.Source
				if opt.Detail != "" {
					capSource += " (" + opt.Detail + ")"
				}
			}
			break
		}
	}

	checksDir := cfg.ChecksDir()
	checksDirSource := sourceBuiltinDefault
	if cfg.Gate.ChecksDir != "" {
		checksDirSource = sourceSettings + " ([gate] checks_dir)"
	}

	var preGateBudgetMS int64
	if gp.TestBudgets.PreGateBudgetMS != nil {
		preGateBudgetMS = *gp.TestBudgets.PreGateBudgetMS
	}

	return &configGatePolicy{
		Mode:            mode,
		LandingStrategy: gp.LandingStrategy,
		BudgetMS:        gp.BudgetMS,
		LaneBase:        gp.LaneBase,
		PreGateBudgetMS: preGateBudgetMS,
		HeavyCadence: configHeavyCadence{
			Enabled:         gp.HeavyCadence.Enabled(),
			IntervalMinutes: gp.HeavyCadence.IntervalMinutes,
			CommitThreshold: gp.HeavyCadence.CommitThreshold,
			DecoupleTrunk:   gp.HeavyCadence.DecoupleTrunk,
		},
		ConcurrentGateCap:       capVal,
		ConcurrentGateCapSource: capSource,
		Source:                  source,
		Path:                    policyPath,
		Hash:                    hash,
		ChecksDir:               checksDir,
		ChecksDirSource:         checksDirSource,
	}, nil
}

func formatHeavyCadence(hc configHeavyCadence) string {
	if !hc.Enabled {
		return "disabled"
	}
	var parts []string
	if hc.IntervalMinutes > 0 {
		parts = append(parts, fmt.Sprintf("interval=%dm", hc.IntervalMinutes))
	}
	if hc.CommitThreshold > 0 {
		parts = append(parts, fmt.Sprintf("commits=%d", hc.CommitThreshold))
	}
	parts = append(parts, fmt.Sprintf("decouple_trunk=%t", hc.DecoupleTrunk))
	return strings.Join(parts, ", ")
}

func printConfigSettings(rows []configSetting, pol *configPolicyState, gp *configGatePolicy) {
	for _, r := range rows {
		value := fmt.Sprint(r.Value)
		if isCapMapKey(r.Key) {
			value = formatCapKeys(r.Caps)
		} else if r.Key == runtimeconfig.SeatProfile {
			if m, ok := r.Value.(map[string]any); ok {
				value = formatSeatProfileValue(m)
			}
		} else if m, ok := r.Value.(map[string]int); ok {
			value = formatCaps(m)
		} else if list, ok := r.Value.([]any); ok {
			parts := make([]string, 0, len(list))
			for _, v := range list {
				parts = append(parts, fmt.Sprint(v))
			}
			value = strings.Join(parts, ", ")
		} else if list, ok := r.Value.([]string); ok {
			value = strings.Join(list, ", ")
		} else if m, ok := r.Value.(map[string]any); ok {
			caps := map[string]int{}
			for k, v := range m {
				caps[k] = asInt(v)
			}
			value = formatCaps(caps)
		}
		source := r.Source
		if r.Detail != "" {
			source += " (" + r.Detail + ")"
		}
		fmt.Printf("%-15s %s\n", r.Key, value)
		fmt.Printf("%-15s source: %s\n", "", source)
		fmt.Printf("%-15s status: %s\n", "", r.Status)
	}
	if pol != nil {
		prof := pol.Profile
		if prof == "" {
			prof = "custom"
		}
		fmt.Printf("%-15s %s\n", "active_policy", pol.Path)
		fmt.Printf("%-15s profile: %s\n", "", prof)
		if pol.Source != "" {
			fmt.Printf("%-15s source: %s\n", "", pol.Source)
		}
		if pol.Hash != "" {
			fmt.Printf("%-15s hash: %s\n", "", pol.Hash)
		}
		if pol.Refusal != "" {
			fmt.Printf("%-15s refusal: %s\n", "", pol.Refusal)
		}
	}
	if gp != nil {
		fmt.Printf("%-15s %s (%s, lane_base=%s, budget_ms=%d)\n",
			"gate_policy", gp.Mode, gp.LandingStrategy, gp.LaneBase, gp.BudgetMS)
		fmt.Printf("%-15s heavy_cadence: %s\n", "", formatHeavyCadence(gp.HeavyCadence))
		fmt.Printf("%-15s concurrent_gate_cap: %d (%s)\n", "", gp.ConcurrentGateCap, gp.ConcurrentGateCapSource)
		policySource := gp.Source
		if gp.Hash != "" {
			policySource += " (" + gp.Hash + ")"
		}
		fmt.Printf("%-15s checks_policy: %s\n", "", policySource)
		fmt.Printf("%-15s checks_dir: %s (%s)\n", "", gp.ChecksDir, gp.ChecksDirSource)
	}
}

func formatSeatProfileValue(m map[string]any) string {
	raw, err := json.Marshal(m)
	if err != nil {
		return fmt.Sprint(m)
	}
	sel, err := policy.DecodeSeatProfile(raw)
	if err != nil {
		return string(raw)
	}
	return sel.Display()
}

func formatCaps(m map[string]int) string {
	if len(m) == 0 {
		return "(none)"
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", k, m[k]))
	}
	return strings.Join(parts, " ")
}
