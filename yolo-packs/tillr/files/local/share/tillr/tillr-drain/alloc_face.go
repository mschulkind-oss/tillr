package main

import (
	"context"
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
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

// alloc_face.go is `tillr drain alloc`, the operator face that sets, replaces, clears or resets
// one checkout's per-key caps (docs/design/tillr-live-drain-config.md §4.2, D-LD13). It and
// `tillr drain config` read the caps through the same baseline reader and the same resolver,
// so the two faces cannot disagree about what a key's effective cap is.

// capBaseline is the policy in force's three cap maps, or the reason they could not be read.
// Policy is set only when the policy loaded; Origin says which rung supplied it.
type capBaseline struct {
	Caps   runtimeconfig.CapBaselines
	Policy *policy.Policy
	Ref    string
	Origin string
	Err    error
}

// readCapBaseline finds the policy in force the way `tillr drain config` does: the policy a
// loop recorded, else a stored policy_path, else the rung walk the loop itself uses (which
// includes a stored seat_profile). A policy that cannot load is reported in Err, not fatal, so
// config can still show the stored overrides.
func readCapBaseline(ctx context.Context, root, storePath string, cfg settings.Settings) capBaseline {
	if state, err := drain.ReadPolicyState(root); err == nil {
		p, perr := drain.EffectivePolicy(root, "")
		return baselineFrom(p, perr, state.Ref, "recorded by the running loop")
	}
	stored, err := runtimeconfig.Read(ctx, storePath)
	if err != nil {
		return capBaseline{Err: err}
	}
	if ref, ok := stored[runtimeconfig.PolicyPath].Value.(string); ok && ref != "" {
		p, perr := drain.LoadPolicyAt(root, ref)
		return baselineFrom(p, perr, ref, "stored policy_path")
	}
	ref, _, _, origin, _, _, err := resolvePolicyAndProfileOptionsWithStore(root, storePath, false, map[string]bool{}, "", "", "", cfg)
	if err != nil {
		return capBaseline{Err: err}
	}
	p, perr := drain.LoadPolicyAt(root, ref)
	return baselineFrom(p, perr, ref, origin)
}

func baselineFrom(p *policy.Policy, err error, ref, origin string) capBaseline {
	if err != nil {
		return capBaseline{Ref: ref, Origin: origin, Err: err}
	}
	return capBaseline{
		Caps:   runtimeconfig.CapBaselines{Backend: p.BackendCaps, Seat: p.SeatCaps, Work: p.WorkCaps},
		Policy: p,
		Ref:    ref,
		Origin: origin,
	}
}

// resolveCapView overlays the checkout's stored overrides on the baselines. A store that does
// not exist yet stores no override, so the baseline alone applies.
func resolveCapView(ctx context.Context, storePath string, base runtimeconfig.CapBaselines) (runtimeconfig.ResolvedCaps, error) {
	s, err := store.OpenRead(ctx, storePath)
	if errors.Is(err, fs.ErrNotExist) {
		return baselineOnlyCaps(base), nil
	}
	if err != nil {
		return runtimeconfig.ResolvedCaps{}, err
	}
	defer s.Close()
	var out runtimeconfig.ResolvedCaps
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var resolveErr error
		out, resolveErr = runtimeconfig.ResolveCapsFromReader(r, base)
		return resolveErr
	})
	return out, err
}

// baselineOnlyCaps is the answer for a missing store: every baseline key keeps the policy's cap.
func baselineOnlyCaps(base runtimeconfig.CapBaselines) runtimeconfig.ResolvedCaps {
	view := func(m map[string]int) runtimeconfig.CapMapView {
		names := make([]string, 0, len(m))
		for name := range m {
			names = append(names, name)
		}
		sort.Strings(names)
		v := runtimeconfig.CapMapView{Entries: make([]runtimeconfig.CapEntry, 0, len(names)), Caps: map[string]int{}}
		for _, name := range names {
			c := m[name]
			v.Entries = append(v.Entries, runtimeconfig.CapEntry{Key: name, Cap: &c, Source: runtimeconfig.CapSourcePolicy})
			v.Caps[name] = c
		}
		return v
	}
	return runtimeconfig.ResolvedCaps{Backend: view(base.Backend), Seat: view(base.Seat), Work: view(base.Work)}
}

// capKeyView is one key's effective cap, with the source that supplied it. Cap is nil for a
// removed cap (`none`), which prints as none.
type capKeyView struct {
	Map    string `json:"map"`
	Name   string `json:"name"`
	Cap    *int   `json:"cap"`
	Source string `json:"source"`
}

func capKeysOf(mapName string, v runtimeconfig.CapMapView) []capKeyView {
	out := make([]capKeyView, 0, len(v.Entries))
	for _, e := range v.Entries {
		out = append(out, capKeyView{Map: mapName, Name: e.Key, Cap: e.Cap, Source: e.Source})
	}
	return out
}

func isCapMapKey(key string) bool {
	return key == runtimeconfig.BackendCaps || key == runtimeconfig.SeatCaps || key == runtimeconfig.WorkCaps
}

// formatCapKeys renders keys as `name=cap (source)`, with a removed cap as `name=none`.
func formatCapKeys(keys []capKeyView) string {
	if len(keys) == 0 {
		return "(none)"
	}
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		value := "none"
		if k.Cap != nil {
			value = strconv.Itoa(*k.Cap)
		}
		parts = append(parts, fmt.Sprintf("%s=%s (%s)", k.Name, value, k.Source))
	}
	return strings.Join(parts, ", ")
}

// parseAllocOptions checks every option's form before anything is written: NAME=VALUE, a
// value of zero or more, none or reset, and no key repeated within one command.
func parseAllocOptions(backends, seats, works []string) ([]runtimeconfig.CapOp, error) {
	groups := []struct {
		flag, mapName string
		raw           []string
	}{
		{"backend", runtimeconfig.BackendCaps, backends},
		{"seat", runtimeconfig.SeatCaps, seats},
		{"work", runtimeconfig.WorkCaps, works},
	}
	var ops []runtimeconfig.CapOp
	seen := map[string]bool{}
	for _, g := range groups {
		for _, raw := range g.raw {
			name, value, ok := strings.Cut(raw, "=")
			name = strings.TrimSpace(name)
			if !ok || name == "" {
				return nil, drain.Usagef("--%s %q: want NAME=VALUE", g.flag, raw)
			}
			op := runtimeconfig.CapOp{Map: g.mapName, Name: name}
			switch value {
			case "none":
				op.Kind = runtimeconfig.CapNone
			case "reset":
				op.Kind = runtimeconfig.CapReset
			default:
				n, err := strconv.Atoi(value)
				if err != nil || n < 0 {
					return nil, drain.Usagef("--%s %s=%s: VALUE must be a number of zero or more, none or reset", g.flag, name, value)
				}
				op.Kind = runtimeconfig.CapSetNumber
				op.Cap = n
			}
			id := g.mapName + "\x00" + name
			if seen[id] {
				return nil, drain.Usagef("--%s %s is repeated: a key may appear once in one command", g.flag, name)
			}
			seen[id] = true
			ops = append(ops, op)
		}
	}
	if len(ops) == 0 {
		return nil, drain.Usagef("alloc needs at least one --backend, --seat or --work NAME=VALUE")
	}
	return ops, nil
}

// affectedCapKeys reports each changed key's effective cap after the write. A key with no
// baseline and no override has no cap, so it reports none from the policy.
func affectedCapKeys(ops []runtimeconfig.CapOp, view runtimeconfig.ResolvedCaps) []capKeyView {
	byMap := map[string]runtimeconfig.CapMapView{
		runtimeconfig.BackendCaps: view.Backend,
		runtimeconfig.SeatCaps:    view.Seat,
		runtimeconfig.WorkCaps:    view.Work,
	}
	out := make([]capKeyView, 0, len(ops))
	for _, op := range ops {
		k := capKeyView{Map: op.Map, Name: op.Name, Source: runtimeconfig.CapSourcePolicy}
		for _, e := range byMap[op.Map].Entries {
			if e.Key == op.Name {
				k.Cap = e.Cap
				k.Source = e.Source
			}
		}
		out = append(out, k)
	}
	return out
}

type allocResult struct {
	Store       string       `json:"store"`
	LoopPresent bool         `json:"loop_present"`
	ChangedMaps []string     `json:"changed_maps"`
	Keys        []capKeyView `json:"keys"`
	Policy      string       `json:"policy,omitempty"`
	Baseline    string       `json:"baseline_error,omitempty"`
}

func allocFace(args []string) int {
	fs := newFlagSet("alloc")
	root := fs.String("root", "", "the repository whose checkout the caps apply to (default store: <root>/.tillr/state.db)")
	path := fs.String("store", "", "the loop's store (default: <root>/.tillr/state.db)")
	var backends, seats, works repeatedFlag
	fs.Var(&backends, "backend", "a backend cap as NAME=VALUE: a number of zero or more (zero pauses new claims), none (no cap) or reset (the policy's cap again); repeatable")
	fs.Var(&seats, "seat", "a seat cap as NAME=VALUE, with the same VALUE as --backend; repeatable")
	fs.Var(&works, "work", "a work cap as NAME=VALUE (fixer, mechanic or name@vN), with the same VALUE as --backend; repeatable")
	asJSON := fs.Bool("json", false, "print the affected keys as JSON")
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	if *path == "" {
		if *root == "" {
			return fail(drain.Usagef("alloc needs --root <repository> or --store <path>"))
		}
		*path = filepath.Join(*root, ".tillr", "state.db")
	}
	if *root == "" {
		// The default store sits at <root>/.tillr/state.db, so a store named by path implies its checkout.
		*root = filepath.Dir(filepath.Dir(*path))
	}
	ops, err := parseAllocOptions(backends, seats, works)
	if err != nil {
		return fail(err)
	}
	ctx := context.Background()
	cfg, err := settings.Read(*root)
	if err != nil {
		return fail(err)
	}
	base := readCapBaseline(ctx, *root, *path, cfg)
	for _, op := range ops {
		if op.Kind == runtimeconfig.CapReset {
			continue
		}
		if base.Policy == nil {
			return fail(drain.Usagef("alloc cannot check %s %q: the active policy did not load (%v); reset needs no check", op.Map, op.Name, base.Err))
		}
		if err := policy.CheckCapName(*base.Policy, op.Map, op.Name, *root); err != nil {
			return fail(err)
		}
	}
	if _, err := os.Stat(*path); err != nil {
		return fail(fmt.Errorf("alloc: no store at %s: %w", *path, err))
	}
	at := time.Now().UTC()
	operator, err := user.Current()
	if err != nil {
		return fail(err)
	}
	live, _ := drain.HasLiveLoop(ctx, *path, at)
	changed, err := runtimeconfig.MergeCaps(ctx, *path, ops, operator.Username, at, live)
	if err != nil {
		return fail(err)
	}
	view, err := resolveCapView(ctx, *path, base.Caps)
	if err != nil {
		return fail(err)
	}
	res := allocResult{
		Store:       *path,
		LoopPresent: live,
		ChangedMaps: append([]string{}, changed...),
		Keys:        affectedCapKeys(ops, view),
	}
	if base.Ref != "" {
		res.Policy = base.Ref
	}
	if base.Err != nil {
		res.Baseline = base.Err.Error()
	}
	if *asJSON {
		raw, err := json.MarshalIndent(res, "", "  ")
		if err != nil {
			return fail(err)
		}
		fmt.Println(string(raw))
		return record.ExitOK
	}
	if len(changed) == 0 {
		fmt.Printf("alloc: %s already holds these caps; nothing written\n", *path)
	} else {
		when := "the next start applies it"
		if live {
			when = "the running loop applies it at its next pass"
		}
		fmt.Printf("alloc: saved %s in %s (drain_runtime_config); %s\n", strings.Join(changed, ", "), *path, when)
	}
	zero := false
	for _, k := range res.Keys {
		fmt.Printf("  %s %s: %s\n", k.Map, k.Name, formatCapKeys([]capKeyView{k}))
		if k.Cap != nil && *k.Cap == 0 {
			zero = true
		}
	}
	if zero {
		fmt.Println("  a zero cap pauses new claims on its key; work already running continues")
	}
	if base.Err != nil {
		fmt.Printf("alloc: the baseline caps are missing because the policy did not load: %v\n", base.Err)
	}
	return record.ExitOK
}
