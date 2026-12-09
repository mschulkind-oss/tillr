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
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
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
}

type configPolicyState struct {
	Profile string `json:"profile,omitempty"`
	Path    string `json:"path,omitempty"`
	Source  string `json:"source,omitempty"`
	Hash    string `json:"hash,omitempty"`
	Refusal string `json:"refusal,omitempty"`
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
	var polState *configPolicyState
	if state, stateErr := drain.ReadPolicyState(*root); stateErr == nil {
		polState = &configPolicyState{
			Profile: state.Profile,
			Path:    state.Ref,
			Source:  state.Source,
			Hash:    state.Hash,
			Refusal: state.Refusal,
		}
	}
	if *asJSON {
		out := struct {
			Settings []configSetting    `json:"settings"`
			Policy   *configPolicyState `json:"policy,omitempty"`
		}{Settings: rows, Policy: polState}
		raw, err := json.MarshalIndent(out, "", "  ")
		if err != nil {
			return fail(err)
		}
		fmt.Println(string(raw))
		return record.ExitOK
	}
	printConfigSettings(rows, polState)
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
	last.Status = laneStatus(ctx, storePath, live, effectiveOrdinary)

	express := configSetting{Key: runtimeconfig.ExpressLanes, Value: int(cfg.Lanes.Express), Source: sourceBuiltinDefault}
	if cfg.Lanes.Express > 0 {
		express.Source, express.Detail = sourceSettings, "[lanes] express"
	}
	add(express)
	out[len(out)-1].Status = settledStatus(live)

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

	for _, key := range []string{runtimeconfig.BackendCaps, runtimeconfig.SeatCaps, runtimeconfig.WorkCaps} {
		add(configSetting{Key: key, Value: map[string]int{}, Source: sourceBuiltinDefault})
		out[len(out)-1].Status = settledStatus(live)
	}
	add(configSetting{Key: runtimeconfig.DispatchIntakeSources, Value: "all", Source: sourceBuiltinDefault})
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

// laneStatus reports the target against the lanes that hold a run now, so a
// lowered target shows its draining lanes.
func laneStatus(ctx context.Context, storePath string, live bool, target int) string {
	if !live {
		return fmt.Sprintf("settled (no loop running; %d at the next start)", target)
	}
	active := 0
	if s, err := store.OpenRead(ctx, storePath); err == nil {
		defer s.Close()
		_ = s.ReadTx(ctx, func(r *store.Reader) error {
			var exists bool
			if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='lanes')`).Scan(&exists); err != nil || !exists {
				return err
			}
			return r.QueryRow(`SELECT COUNT(*) FROM lanes WHERE run_id IS NOT NULL AND run_id != '' AND lane_id NOT LIKE 'express-%'`).Scan(&active)
		})
	} else if errors.Is(err, fs.ErrNotExist) {
		return "settled"
	}
	if active > target {
		return fmt.Sprintf("%d active, %d draining toward target %d", active, active-target, target)
	}
	return fmt.Sprintf("%d active of target %d", active, target)
}

func printConfigSettings(rows []configSetting, pol *configPolicyState) {
	for _, r := range rows {
		value := fmt.Sprint(r.Value)
		if r.Key == runtimeconfig.SeatProfile {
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
