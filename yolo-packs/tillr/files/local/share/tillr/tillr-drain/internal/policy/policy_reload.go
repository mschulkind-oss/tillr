package policy

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
)

// StartOption records one resolved loop start option and where it came from.
type StartOption struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Source string `json:"source"`
	Detail string `json:"detail,omitempty"`
}

// SkippedProfileQuota records why a higher-ranked profile in the list is currently bypassed.
type SkippedProfileQuota struct {
	Profile         string        `json:"profile"`
	Backend         string        `json:"backend"`
	Windows         []QuotaWindow `json:"windows,omitempty"`
	Reserve         float64       `json:"reserve"`
	ReopenThreshold float64       `json:"reopen_threshold,omitempty"`
	ResetAt         *time.Time    `json:"reset_at,omitempty"`
}

// PolicyState is the last policy accepted by a loop, not a fresh interpretation
// of the file on disk. Content retains seat lists in their original JSON shape.
type PolicyState struct {
	Ref             string                `json:"ref"`
	Source          string                `json:"source,omitempty"`
	Profile         string                `json:"profile,omitempty"`
	Profiles        []string              `json:"profiles,omitempty"`
	ProfileIndex    int                   `json:"profile_index"`
	Summary         string                `json:"summary,omitempty"`
	Why             string                `json:"why,omitempty"`
	SwitchedFrom    string                `json:"switched_from,omitempty"`
	SwitchedAt      *time.Time            `json:"switched_at,omitempty"`
	SkippedProfiles []SkippedProfileQuota `json:"skipped_profiles,omitempty"`
	Hash            string                `json:"hash"`
	DiskHash        string                `json:"disk_hash"`
	Content         string                `json:"content"`
	Refusal         string                `json:"refusal,omitempty"`
	StartOptions    []StartOption         `json:"start_options,omitempty"`
	At              time.Time             `json:"at"`
}

type PolicyChange struct {
	At          time.Time `json:"at"`
	OldHash     string    `json:"old_hash"`
	NewHash     string    `json:"new_hash"`
	InForceHash string    `json:"in_force_hash"`
	Refusal     string    `json:"refusal,omitempty"`
}

func PolicyStateFile(root string) string {
	return filepath.Join(drainmodel.LoopDir(root), "backend-policy.json")
}

func ReadPolicyState(root string) (PolicyState, error) {
	var state PolicyState
	raw, err := os.ReadFile(PolicyStateFile(root))
	if err != nil {
		return state, drainmodel.Usagef("reading the policy in force: %v", err)
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		return state, drainmodel.Usagef("reading the policy in force: %v", err)
	}
	if ContentHash([]byte(state.Content)) != state.Hash {
		return state, drainmodel.Usagef("the recorded policy content does not match its hash")
	}
	if _, err := DecodePolicyAt(root, state.Ref, []byte(state.Content)); err != nil {
		return state, err
	}
	return state, nil
}

func ContentHash(raw []byte) string { return fmt.Sprintf("%x", sha256.Sum256(raw)) }

func ReadPolicyContent(ref string) (*Policy, []byte, string, error) {
	return ReadPolicyContentAt("", ref)
}

// ReadPolicyContentAt is ReadPolicyContent against a repository root's seat catalog.
func ReadPolicyContentAt(root, ref string) (*Policy, []byte, string, error) {
	raw, err := os.ReadFile(ref)
	if err != nil {
		return nil, nil, "", drainmodel.Usagef("reading the policy %s: %v", ref, err)
	}
	p, err := DecodePolicyAt(root, ref, raw)
	return p, raw, ContentHash(raw), err
}

// EffectivePolicy uses the loop's accepted snapshot when it names this file.
// Without a loop snapshot, a standalone read still checks its explicit input.
func EffectivePolicy(root, ref string) (*Policy, error) {
	withRoot := func(p *Policy, err error) (*Policy, error) {
		if err == nil && p != nil && root != "" {
			for _, name := range BackendNames(p.Backends) {
				if _, resErr := ResolveAdapterPath(root, p.Backends[name].Adapter); resErr != nil {
					return nil, drainmodel.Usagef("the policy's backend %q: %v", name, resErr)
				}
			}
			p.Root = root
		}
		return p, err
	}
	state, err := ReadPolicyState(root)
	if err != nil {
		if _, statErr := os.Stat(PolicyStateFile(root)); os.IsNotExist(statErr) {
			return withRoot(LoadPolicyAt(root, ref))
		}
		return nil, err
	}
	if ref != "" {
		a, e := filepath.Abs(ref)
		if e != nil {
			return nil, e
		}
		b, e := filepath.Abs(state.Ref)
		if e != nil {
			return nil, e
		}
		if a != b {
			return withRoot(LoadPolicyAt(root, ref))
		}
	}
	return withRoot(DecodePolicyAt(root, state.Ref, []byte(state.Content)))
}

// ReloadTarget holds pointers to Loop's policy configuration fields updated
// when seat_profile changes at a pass boundary.
type ReloadTarget struct {
	PolicyRef   *string
	Source      *string
	Profile     *string
	Profiles    *[]string
	ProfileRefs *[]string
	Loaded      *[]*Policy
	// ConfigDir, when set, is the per-user configuration directory; empty resolves it from
	// the process environment (ResolveConfigDir).
	ConfigDir string
	// ResolveLower re-walks the policy rungs below seat_profile after that saved override is removed.
	ResolveLower func() (LowerPolicySelection, error)
}

// LowerPolicySelection is the result of re-walking policy sources below the saved override.
type LowerPolicySelection struct {
	Selection SeatProfileSelection
	Source    string
	Detail    string
}

// RefreshPolicy reloads policyRef on the pass goroutine. A request already handed
// to a worker is immutable; replacing the policy pointer cannot rewrite that request.
func RefreshPolicy(root, policyRef string, now func() time.Time, mu *sync.RWMutex, active **Policy, state *PolicyState, recorded *bool, reportf func(string, ...any)) error {
	return refreshPolicyFile(root, policyRef, nil, now, mu, active, state, recorded, reportf)
}

// RefreshPolicyWithStore checks seat_profile in drain_runtime_config first; when a
// new selection is present it resolves and validates it, replacing the active
// policy/profile list on success or recording PolicyState.Refusal while keeping the
// last accepted policy running on failure. Removing an operator selection re-walks
// the lower rungs. Otherwise it reloads the active policy file on disk if modified.
func RefreshPolicyWithStore(ctx context.Context, root, storePath string, target ReloadTarget, now func() time.Time, mu *sync.RWMutex, active **Policy, state *PolicyState, recorded *bool, reportf func(string, ...any)) error {
	if storePath != "" {
		sel, found, readErr := ReadSeatProfile(ctx, storePath)
		if readErr != nil {
			diskHash := ContentHash([]byte("seat_profile_err:" + readErr.Error()))
			return recordPolicyRefusal(root, state.Ref, diskHash, readErr.Error(), now, mu, active, state, recorded, reportf)
		}
		if found {
			mu.RLock()
			matches := selMatchesState(sel, *state)
			mu.RUnlock()
			if !matches {
				return refreshFromSeatProfile(root, sel, "operator", "seat_profile", target, now, mu, active, state, recorded, reportf)
			}
			return refreshActivePolicyFile(root, target, now, mu, active, state, recorded, reportf)
		}
		mu.RLock()
		wasOperator := state.Source == "operator"
		mu.RUnlock()
		if wasOperator && target.ResolveLower != nil {
			lower, err := target.ResolveLower()
			if err != nil {
				diskHash := ContentHash([]byte("lower_policy_err:" + err.Error()))
				return recordPolicyRefusal(root, state.Ref, diskHash, err.Error(), now, mu, active, state, recorded, reportf)
			}
			return refreshFromSeatProfile(root, lower.Selection, lower.Source, lower.Detail, target, now, mu, active, state, recorded, reportf)
		}
	}
	return refreshActivePolicyFile(root, target, now, mu, active, state, recorded, reportf)
}

func refreshActivePolicyFile(root string, target ReloadTarget, now func() time.Time, mu *sync.RWMutex, active **Policy, state *PolicyState, recorded *bool, reportf func(string, ...any)) error {
	fallback := ""
	if target.PolicyRef != nil {
		fallback = *target.PolicyRef
	}
	ref := ActivePolicyRef(mu, state, fallback)
	if ref == "" {
		return nil
	}
	return refreshPolicyFile(root, ref, target.Loaded, now, mu, active, state, recorded, reportf)
}

func selMatchesState(sel SeatProfileSelection, state PolicyState) bool {
	if sel.Path != "" {
		if state.Profile != "" || len(state.Profiles) > 0 || state.Ref == "" {
			return false
		}
		a, errA := filepath.Abs(state.Ref)
		b, errB := filepath.Abs(sel.Path)
		if errA != nil || errB != nil {
			return filepath.Clean(state.Ref) == filepath.Clean(sel.Path)
		}
		return a == b
	}
	names := sel.Names()
	if len(names) == 0 {
		return false
	}
	if len(names) == 1 {
		if state.Profile != names[0] {
			return false
		}
		return len(state.Profiles) == 0 || (len(state.Profiles) == 1 && state.Profiles[0] == names[0])
	}
	return slices.Equal(state.Profiles, names)
}

func refreshFromSeatProfile(root string, sel SeatProfileSelection, source, detail string, target ReloadTarget, now func() time.Time, mu *sync.RWMutex, active **Policy, state *PolicyState, recorded *bool, reportf func(string, ...any)) error {
	var configDir string
	if sel.Path == "" {
		var err error
		configDir = target.ConfigDir
		if configDir == "" {
			configDir, err = ResolveConfigDir()
		}
		if err != nil {
			diskHash := ContentHash([]byte("seat_profile:" + sel.Display()))
			return recordPolicyRefusal(root, state.Ref, diskHash, err.Error(), now, mu, active, state, recorded, reportf)
		}
	}
	newRef, names, refs, err := ResolveSeatProfileSelection(configDir, sel)
	if err != nil {
		diskHash := ContentHash([]byte("seat_profile:" + sel.Display()))
		return recordPolicyRefusal(root, state.Ref, diskHash, err.Error(), now, mu, active, state, recorded, reportf)
	}
	var loaded []*Policy
	var firstRaw []byte
	var firstHash string
	if len(refs) > 0 {
		loaded = make([]*Policy, 0, len(refs))
		for i, r := range refs {
			p, raw, h, readErr := ReadPolicyContentAt(root, r)
			if i == 0 {
				firstRaw, firstHash = raw, h
			}
			if readErr != nil {
				diskHash := h
				if diskHash == "" {
					diskHash = ContentHash([]byte("seat_profile:" + sel.Display() + ":" + r))
				}
				return recordPolicyRefusal(root, state.Ref, diskHash, fmt.Sprintf("profile %q: %v", names[i], readErr), now, mu, active, state, recorded, reportf)
			}
			if refErr := p.RefuseDispatch(fmt.Sprintf("profile %q", names[i])); refErr != nil {
				return recordPolicyRefusal(root, state.Ref, h, refErr.Error(), now, mu, active, state, recorded, reportf)
			}
			if len(refs) > 1 {
				if err := p.CheckAdapters(root); err != nil {
					return recordPolicyRefusal(root, state.Ref, h, fmt.Sprintf("profile %q: %v", names[i], err), now, mu, active, state, recorded, reportf)
				}
			}
			p.Root = root
			p.Profile = names[i]
			loaded = append(loaded, p)
		}
		if qErr := CheckQuotaGroups(loaded...); qErr != nil {
			return recordPolicyRefusal(root, state.Ref, firstHash, qErr.Error(), now, mu, active, state, recorded, reportf)
		}
	} else {
		p, raw, h, readErr := ReadPolicyContentAt(root, newRef)
		firstRaw, firstHash = raw, h
		if readErr != nil {
			diskHash := h
			if diskHash == "" {
				diskHash = ContentHash([]byte("seat_profile:" + newRef))
			}
			return recordPolicyRefusal(root, state.Ref, diskHash, readErr.Error(), now, mu, active, state, recorded, reportf)
		}
		if refErr := p.RefuseDispatch("policy " + newRef); refErr != nil {
			return recordPolicyRefusal(root, state.Ref, h, refErr.Error(), now, mu, active, state, recorded, reportf)
		}
		p.Root = root
		p.Profile = ""
		loaded = []*Policy{p}
	}

	at := now().UTC()
	mu.Lock()
	old := *state
	newProfile := ""
	if len(names) > 0 {
		newProfile = names[0]
	}
	why := "switched via " + detail
	if detail == "" {
		why = "switched via " + source
	}
	if len(names) > 1 {
		why = fmt.Sprintf("preferred profile (1/%d); %s", len(names), why)
	}
	next := old
	next.Ref = newRef
	next.Source = source
	next.Profile = newProfile
	next.Profiles = append([]string(nil), names...)
	next.ProfileIndex = 0
	if old.Profile != "" {
		next.SwitchedFrom = old.Profile
	} else {
		next.SwitchedFrom = old.Ref
	}
	next.SwitchedAt = &at
	next.Summary = loaded[0].EffectiveSummary()
	next.Why = why
	next.SkippedProfiles = nil
	next.Hash = firstHash
	next.DiskHash = firstHash
	next.Content = string(firstRaw)
	next.Refusal = ""
	next.At = at

	*active = loaded[0]
	if target.PolicyRef != nil {
		*target.PolicyRef = newRef
	}
	if target.Source != nil {
		*target.Source = source
	}
	if target.Profile != nil {
		*target.Profile = newProfile
	}
	if target.Profiles != nil {
		*target.Profiles = append([]string(nil), names...)
	}
	if target.ProfileRefs != nil {
		*target.ProfileRefs = append([]string(nil), refs...)
	}
	if target.Loaded != nil {
		*target.Loaded = loaded
	}
	*state, *recorded = next, true
	mu.Unlock()

	change := PolicyChange{At: at, OldHash: old.DiskHash, NewHash: firstHash, InForceHash: next.Hash}
	if err := WritePolicyState(root, next, change); err != nil {
		return err
	}
	reportf("loop: policy change %s -> %s accepted (%s=%s)\n", old.DiskHash, firstHash, detail, sel.Display())
	reportf("loop: policy in force %s: %s\n", next.Hash, loaded[0].MappingLine())
	return nil
}

func recordPolicyRefusal(root, ref, diskHash, refusal string, now func() time.Time, mu *sync.RWMutex, active **Policy, state *PolicyState, recorded *bool, reportf func(string, ...any)) error {
	mu.Lock()
	old := *state
	if *recorded && old.DiskHash == diskHash && old.Refusal == refusal {
		mu.Unlock()
		return nil
	}
	at := now().UTC()
	next := old
	if ref != "" {
		next.Ref = ref
	}
	next.DiskHash, next.Refusal, next.At = diskHash, refusal, at
	*state, *recorded = next, true
	cur := *active
	mu.Unlock()

	change := PolicyChange{At: at, OldHash: old.DiskHash, NewHash: diskHash, InForceHash: next.Hash, Refusal: refusal}
	if err := WritePolicyState(root, next, change); err != nil {
		return err
	}
	reportf("loop: policy change %s -> %s refused: %s\n", old.DiskHash, diskHash, refusal)
	if cur != nil {
		reportf("loop: policy in force %s: %s\n", next.Hash, cur.MappingLine())
	}
	return nil
}

func refreshPolicyFile(root, policyRef string, loaded *[]*Policy, now func() time.Time, mu *sync.RWMutex, active **Policy, state *PolicyState, recorded *bool, reportf func(string, ...any)) error {
	if policyRef == "" {
		return nil
	}
	p, raw, hash, err := ReadPolicyContentAt(root, policyRef)
	if err == nil {
		targetName := "policy " + policyRef
		mu.RLock()
		prof := state.Profile
		mu.RUnlock()
		if prof != "" {
			targetName = fmt.Sprintf("profile %q", prof)
		}
		err = p.RefuseDispatch(targetName)
	}
	if err == nil && loaded != nil {
		mu.RLock()
		policies, _ := AllPolicies(p, *loaded, state.ProfileIndex)
		mu.RUnlock()
		if len(policies) > 1 {
			err = CheckQuotaGroups(policies...)
			if err == nil {
				err = p.CheckAdapters(root)
			}
		}
	}
	refusal := ""
	if err != nil {
		refusal = err.Error()
	}
	mu.Lock()
	old := *state
	// Startup initializes DiskHash before it writes the first policy snapshot.
	if *recorded && old.DiskHash == hash && old.Refusal == refusal {
		mu.Unlock()
		return nil
	}
	next := old
	next.Ref = policyRef
	next.DiskHash, next.Refusal, next.At = hash, refusal, now().UTC()
	if err == nil {
		p.Root = root
		p.Profile = old.Profile
		next.Summary = p.EffectiveSummary()
		next.Hash, next.Content = hash, string(raw)
		*active = p
		if loaded != nil && old.ProfileIndex >= 0 && old.ProfileIndex < len(*loaded) {
			(*loaded)[old.ProfileIndex] = p
		}
	}
	*state, *recorded = next, true
	cur := *active
	mu.Unlock()

	change := PolicyChange{At: next.At, OldHash: old.DiskHash, NewHash: hash, InForceHash: next.Hash, Refusal: refusal}
	if err := os.MkdirAll(drainmodel.LoopDir(root), 0o755); err != nil {
		return drainmodel.Externalf("recording policy: %v", err)
	}
	history, err := os.OpenFile(filepath.Join(drainmodel.LoopDir(root), "backend-policy-changes.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return drainmodel.Externalf("recording policy change: %v", err)
	}
	encodeErr := json.NewEncoder(history).Encode(change)
	closeErr := history.Close()
	if encodeErr != nil {
		return drainmodel.Externalf("recording policy change: %v", encodeErr)
	}
	if closeErr != nil {
		return drainmodel.Externalf("recording policy change: %v", closeErr)
	}
	body, err := json.Marshal(next)
	if err != nil {
		return drainmodel.Internalf("encoding policy in force: %v", err)
	}
	path := PolicyStateFile(root)
	if err := os.WriteFile(path+".new", body, 0o644); err != nil {
		return drainmodel.Externalf("recording policy in force: %v", err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		return drainmodel.Externalf("recording policy in force: %v", err)
	}
	if refusal != "" {
		reportf("loop: policy change %s -> %s refused: %s\n", old.DiskHash, hash, refusal)
	} else {
		reportf("loop: policy change %s -> %s accepted\n", old.DiskHash, hash)
	}
	if cur != nil {
		reportf("loop: policy in force %s: %s\n", next.Hash, cur.MappingLine())
	}
	return nil
}

func (p Policy) MappingLine() string {
	parts := []string{"default=" + p.DefaultBackend}
	for _, seat := range p.SeatNames() {
		names := append([]string(nil), p.SeatList(seat)...)
		for i, share := range p.SeatShares[seat] {
			if i < len(names) {
				names[i] += fmt.Sprintf(":%g", share)
			}
		}
		mapping := seat + "=" + strings.Join(names, ",")
		if pick := p.SeatPicks[seat]; pick != "" {
			mapping += " pick=" + pick
		}
		parts = append(parts, mapping)
	}
	return strings.Join(parts, "; ")
}

// Description includes ordered seats, all backend model/effort values and overrides.
func (p Policy) Description() string {
	var out strings.Builder
	fmt.Fprintf(&out, "%s\n", p.MappingLine())
	for _, name := range BackendNames(p.Backends) {
		b := p.Backends[name]
		models := b.Models
		if len(models) == 0 {
			models = []string{b.Model}
		}
		effort := b.Effort
		if effort == "" {
			effort = "(unspecified)"
		}
		fmt.Fprintf(&out, "backend %s: models=%s effort=%s\n", name, strings.Join(models, ","), effort)
	}
	ids := make([]string, 0, len(p.Overrides))
	for id := range p.Overrides {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		fmt.Fprintf(&out, "override %s=%s\n", id, p.Overrides[id])
	}
	return out.String()
}

// AllPolicies returns the ordered list of profile policies with active
// overriding the entry at activeIdx, or a single-element slice holding active
// when no profile list is configured.
func AllPolicies(active *Policy, profiles []*Policy, activeIdx int) ([]*Policy, int) {
	if len(profiles) == 0 {
		if active == nil {
			return nil, 0
		}
		return []*Policy{active}, 0
	}
	out := make([]*Policy, len(profiles))
	copy(out, profiles)
	if activeIdx < 0 || activeIdx >= len(out) {
		activeIdx = 0
	}
	if active != nil {
		out[activeIdx] = active
	}
	return out, activeIdx
}

// WritePolicyState records a policy state the loop has put in force, with one
// history line, the same way RefreshPolicy does for a reload. A profile switch
// uses it: the state names the new profile's file and content.
func WritePolicyState(root string, state PolicyState, change PolicyChange) error {
	if err := os.MkdirAll(drainmodel.LoopDir(root), 0o755); err != nil {
		return drainmodel.Externalf("recording policy: %v", err)
	}
	history, err := os.OpenFile(filepath.Join(drainmodel.LoopDir(root), "backend-policy-changes.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return drainmodel.Externalf("recording policy change: %v", err)
	}
	encodeErr := json.NewEncoder(history).Encode(change)
	closeErr := history.Close()
	if encodeErr != nil {
		return drainmodel.Externalf("recording policy change: %v", encodeErr)
	}
	if closeErr != nil {
		return drainmodel.Externalf("recording policy change: %v", closeErr)
	}
	body, err := json.Marshal(state)
	if err != nil {
		return drainmodel.Internalf("encoding policy in force: %v", err)
	}
	path := PolicyStateFile(root)
	if err := os.WriteFile(path+".new", body, 0o644); err != nil {
		return drainmodel.Externalf("recording policy in force: %v", err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		return drainmodel.Externalf("recording policy in force: %v", err)
	}
	return nil
}
