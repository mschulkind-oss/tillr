package policy

import (
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr/settings"
)

// Profile states a listing assigns.
const (
	ProfileActive  = "active"
	ProfileReady   = "ready"
	ProfileHeld    = "held"
	ProfileInvalid = "invalid"
)

const profileFilePrefix, profileFileSuffix = "backend-policy.", ".json"

// ConfigDirSource names the environment variable that chose the per-user configuration
// directory, in the order ResolveConfigDir tries them.
func ConfigDirSource(getenv func(string) string) string {
	if getenv("TILLR_CONFIG_DIR") != "" {
		return "$TILLR_CONFIG_DIR"
	}
	if xdg := getenv("XDG_CONFIG_HOME"); xdg != "" && filepath.IsAbs(xdg) {
		return "$XDG_CONFIG_HOME"
	}
	return "$HOME"
}

// ProfileEntry is one backend-policy.<name>.json file as a listing reports it.
type ProfileEntry struct {
	Name    string       `json:"name"`
	Path    string       `json:"path"`
	State   string       `json:"state"`
	Summary string       `json:"summary,omitempty"`
	Hold    *ProfileHold `json:"hold,omitempty"`
	Error   string       `json:"error,omitempty"`
}

// ProfileList is the whole `profile list` answer.
type ProfileList struct {
	ConfigDir       string         `json:"config_dir"`
	ConfigDirSource string         `json:"config_dir_source"`
	Active          string         `json:"active,omitempty"`
	Profiles        []ProfileEntry `json:"profiles"`
	Ignored         []string       `json:"ignored,omitempty"`
}

// activeProfileName is the profile the loop's accepted snapshot names, or "".
func activeProfileName(root string) string {
	state, err := ReadPolicyState(root)
	if err != nil {
		return ""
	}
	return state.Profile
}

// validateProfileFile reads and fully validates one profile file without writing anything.
func validateProfileFile(root, path string) (*Policy, string, error) {
	p, _, hash, err := ReadPolicyContentAt(root, path)
	if err != nil {
		return nil, "", err
	}
	if err := p.CheckAdapters(root); err != nil {
		return nil, "", err
	}
	return p, hash, nil
}

func classify(p *Policy, name, active string) string {
	switch {
	case p.Hold != nil:
		return ProfileHeld
	case name == active:
		return ProfileActive
	}
	return ProfileReady
}

// ListProfiles reads configDir (and writes nothing in it) and validates every named profile.
func ListProfiles(root, configDir, source string) (ProfileList, error) {
	out := ProfileList{ConfigDir: configDir, ConfigDirSource: source, Profiles: []ProfileEntry{}}
	out.Active = activeProfileName(root)
	entries, err := os.ReadDir(configDir)
	if err != nil && !os.IsNotExist(err) {
		return out, drainmodel.Usagef("reading %s: %v", configDir, err)
	}
	for _, e := range entries {
		file := e.Name()
		if !strings.HasPrefix(file, profileFilePrefix) || !strings.HasSuffix(file, profileFileSuffix) || len(file) <= len(profileFilePrefix)+len(profileFileSuffix) {
			continue
		}
		name := strings.TrimSuffix(strings.TrimPrefix(file, profileFilePrefix), profileFileSuffix)
		path := filepath.Join(configDir, file)
		if info, err := os.Stat(path); !settings.ValidProfileName(name) || err != nil || info.IsDir() {
			out.Ignored = append(out.Ignored, file)
			continue
		}
		entry := ProfileEntry{Name: name, Path: path}
		p, _, err := validateProfileFile(root, path)
		if err != nil {
			entry.State, entry.Error = ProfileInvalid, err.Error()
		} else {
			entry.State, entry.Summary, entry.Hold = classify(p, name, out.Active), p.EffectiveSummary(), p.Hold
		}
		out.Profiles = append(out.Profiles, entry)
	}
	sort.Slice(out.Profiles, func(i, j int) bool { return out.Profiles[i].Name < out.Profiles[j].Name })
	sort.Strings(out.Ignored)
	return out, nil
}

// WriteText prints the listing the way the operator reads it.
func (l ProfileList) WriteText(w io.Writer) {
	fmt.Fprintf(w, "profiles in %s (from %s)\n", l.ConfigDir, l.ConfigDirSource)
	if len(l.Profiles) == 0 {
		fmt.Fprintln(w, "  no profiles")
	} else {
		fmt.Fprintf(w, "  %-18s %-8s %s\n", "NAME", "STATE", "SUMMARY")
	}
	for _, e := range l.Profiles {
		mark, detail := " ", e.Summary
		if e.State == ProfileActive {
			mark = "*"
		}
		if e.State == ProfileInvalid {
			detail = e.Error
		}
		fmt.Fprintf(w, "%s %-18s %-8s %s\n", mark, e.Name, e.State, oneLine(detail))
	}
	if len(l.Ignored) > 0 {
		fmt.Fprintf(w, "ignored (not a valid profile file name): %s\n", strings.Join(l.Ignored, ", "))
	}
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// BackendRoute is one backend a profile names: what it runs and how its quota is read.
type BackendRoute struct {
	Name       string   `json:"name"`
	Adapter    string   `json:"adapter"`
	Model      string   `json:"model,omitempty"`
	Models     []string `json:"models,omitempty"`
	Effort     string   `json:"effort,omitempty"`
	Quota      []string `json:"quota,omitempty"`
	QuotaGroup string   `json:"quota_group,omitempty"`
	Reserve    float64  `json:"reserve,omitempty"`
}

// SeatShare pairs a backend with its configured share of the seat.
type SeatShare struct {
	Backend string  `json:"backend"`
	Share   float64 `json:"share"`
}

// ProfileShow is the whole `profile show` answer.
type ProfileShow struct {
	Active             string                 `json:"active,omitempty"`
	Profiles           []string               `json:"profiles,omitempty"`
	ConfiguredProfiles []string               `json:"configured_profiles,omitempty"`
	Why                string                 `json:"why,omitempty"`
	SkippedProfiles    []SkippedProfileQuota  `json:"skipped_profiles,omitempty"`
	Name               string                 `json:"name"`
	Path               string                 `json:"path"`
	State              string                 `json:"state"`
	Source             string                 `json:"source,omitempty"`
	Hash               string                 `json:"hash,omitempty"`
	AcceptedHash       string                 `json:"accepted_hash,omitempty"`
	Summary            string                 `json:"summary,omitempty"`
	Hold               *ProfileHold           `json:"hold,omitempty"`
	DefaultBackend     string                 `json:"default_backend"`
	Seats              map[string][]string    `json:"seats"`
	SeatShares         map[string][]SeatShare `json:"seat_shares,omitempty"`
	Escalate           map[string][]string    `json:"escalate,omitempty"`
	BackendCaps        map[string]int         `json:"backend_caps,omitempty"`
	SeatCaps           map[string]int         `json:"seat_caps,omitempty"`
	WorkCaps           map[string]int         `json:"work_caps,omitempty"`
	// UnusedSeats are mapped seats the repository's seat catalog does not declare.
	UnusedSeats []string       `json:"unused_seats,omitempty"`
	Backends    []BackendRoute `json:"backends"`
}

func buildShow(p *Policy, name, path, state string) ProfileShow {
	s := ProfileShow{Name: name, Path: path, State: state, Summary: p.EffectiveSummary(), Hold: p.Hold,
		DefaultBackend: p.DefaultBackend, Seats: map[string][]string{}, Escalate: p.Escalate, UnusedSeats: p.UnusedSeats(),
		SeatShares: map[string][]SeatShare{}, BackendCaps: p.BackendCaps, SeatCaps: p.SeatCaps, WorkCaps: p.WorkCaps}
	for _, seat := range p.SeatNames() {
		s.Seats[seat] = p.SeatList(seat)
		for i, share := range p.SeatShares[seat] {
			s.SeatShares[seat] = append(s.SeatShares[seat], SeatShare{Backend: s.Seats[seat][i], Share: share})
		}
	}
	for _, b := range BackendNames(p.Backends) {
		be := p.Backends[b]
		s.Backends = append(s.Backends, BackendRoute{Name: b, Adapter: be.Adapter, Model: be.Model, Models: be.Models,
			Effort: be.Effort, Quota: be.Quota, QuotaGroup: be.QuotaGroup, Reserve: be.Reserve})
	}
	return s
}

func (s *ProfileShow) setSelection(state PolicyState) {
	s.Active, s.Profiles, s.Why, s.SkippedProfiles = state.Profile, state.Profiles, state.Why, state.SkippedProfiles
}

// ShowActiveProfile reports the profile the loop's accepted snapshot names.
func ShowActiveProfile(root string, configured []string) (ProfileShow, error) {
	state, err := ReadPolicyState(root)
	if err != nil {
		if _, statErr := os.Stat(PolicyStateFile(root)); os.IsNotExist(statErr) && len(configured) > 0 {
			return ProfileShow{ConfiguredProfiles: configured, Why: "no profile is active; no accepted policy snapshot"}, nil
		}
		return ProfileShow{}, drainmodel.Usagef("no profile is active: %v", err)
	}
	if state.Profile == "" {
		if len(configured) > 0 {
			return ProfileShow{ConfiguredProfiles: configured, Why: fmt.Sprintf("no profile is active; policy %s is in force", state.Ref)}, nil
		}
		return ProfileShow{}, drainmodel.Usagef("no profile is active: the policy in force (%s) was not chosen as a profile", state.Ref)
	}
	p, err := DecodePolicyAt(root, state.Ref, []byte(state.Content))
	if err != nil {
		return ProfileShow{}, err
	}
	s := buildShow(p, state.Profile, state.Ref, classify(p, state.Profile, state.Profile))
	s.setSelection(state)
	s.ConfiguredProfiles = configured
	if p.Hold == nil {
		s.Source, s.Hash = state.Source, state.Hash
	}
	return s, nil
}

// ShowNamedProfile loads <configDir>/backend-policy.<name>.json, held or not.
func ShowNamedProfile(root, configDir, name string, configured []string) (ProfileShow, error) {
	if !settings.ValidProfileName(name) {
		return ProfileShow{}, drainmodel.Usagef("profile %q: invalid profile name (must match [a-z0-9][a-z0-9_-]*)", name)
	}
	path := filepath.Join(configDir, profileFilePrefix+name+profileFileSuffix)
	if info, err := os.Stat(path); err != nil || info.IsDir() {
		return ProfileShow{}, drainmodel.Usagef("profile %q not found in %s", name, configDir)
	}
	p, hash, err := validateProfileFile(root, path)
	if err != nil {
		return ProfileShow{}, drainmodel.Usagef("profile %q is invalid: %v", name, err)
	}
	state, stateErr := ReadPolicyState(root)
	if stateErr != nil {
		state = PolicyState{}
	}
	s := buildShow(p, name, path, classify(p, name, state.Profile))
	s.setSelection(state)
	s.ConfiguredProfiles = configured
	s.Hash = hash
	if name == state.Profile {
		s.Source = state.Source
		if hash != state.Hash {
			s.AcceptedHash = state.Hash
		}
	}
	return s, nil
}

// WriteText prints the profile in full.
func (s ProfileShow) WriteText(w io.Writer) {
	if s.Name != "" {
		fmt.Fprintf(w, "profile: %s\npath: %s\nstate: %s\n", s.Name, s.Path, s.State)
	}
	if len(s.ConfiguredProfiles) > 0 {
		fmt.Fprintf(w, "configured fallback chain: %s\n", strings.Join(s.ConfiguredProfiles, " -> "))
	}
	if len(s.Profiles) > 0 {
		fmt.Fprintf(w, "accepted fallback chain: %s\n", strings.Join(s.Profiles, " -> "))
		active := slices.Index(s.Profiles, s.Active)
		for i, name := range s.Profiles {
			switch {
			case i == active:
				fmt.Fprintf(w, "  %s: active\n", name)
			case active >= 0 && i > active:
				fmt.Fprintf(w, "  %s: not selected (later than active)\n", name)
			default:
				fmt.Fprintf(w, "  %s: skipped\n", name)
			}
		}
	}
	if s.Active != "" && (s.Name != s.Active || len(s.Profiles) > 0) {
		fmt.Fprintf(w, "active profile: %s\n", s.Active)
	}
	if s.Why != "" {
		fmt.Fprintf(w, "selection: %s\n", oneLine(s.Why))
	}
	for _, skip := range s.SkippedProfiles {
		fmt.Fprintf(w, "  skipped %s: quota closed on %s\n", skip.Profile, skip.Backend)
	}
	if s.Name == "" {
		return
	}
	if s.Source != "" {
		fmt.Fprintf(w, "source: %s\n", s.Source)
	}
	if s.AcceptedHash != "" {
		fmt.Fprintf(w, "disk hash: %s\naccepted hash: %s\n", s.Hash, s.AcceptedHash)
	} else if s.Hash != "" {
		fmt.Fprintf(w, "hash: %s\n", s.Hash)
	}
	if s.Summary != "" {
		fmt.Fprintf(w, "summary: %s\n", oneLine(s.Summary))
	}
	if s.Hold != nil {
		fmt.Fprintf(w, "hold: %s\n", oneLine(s.Hold.Reason))
		if len(s.Hold.DependsOn) > 0 {
			fmt.Fprintf(w, "hold depends on: %s\n", strings.Join(s.Hold.DependsOn, ", "))
		}
	}
	fmt.Fprintf(w, "default backend: %s\nseats:\n", s.DefaultBackend)
	for _, seat := range sortedKeys(s.Seats) {
		note := ""
		if slices.Contains(s.UnusedSeats, seat) {
			note = " (unused: not in the seat catalog)"
		}
		routes := s.Seats[seat]
		if shares := s.SeatShares[seat]; len(shares) > 0 {
			routes = make([]string, 0, len(shares))
			for _, share := range shares {
				routes = append(routes, fmt.Sprintf("%s (share %g)", share.Backend, share.Share))
			}
		}
		fmt.Fprintf(w, "  %-12s %s%s\n", seat, strings.Join(routes, ", "), note)
	}
	if len(s.Escalate) > 0 {
		fmt.Fprintln(w, "escalation:")
		for _, seat := range sortedKeys(s.Escalate) {
			fmt.Fprintf(w, "  %-12s %s\n", seat, strings.Join(s.Escalate[seat], " -> "))
		}
	}
	fmt.Fprintln(w, "backends:")
	for _, b := range s.Backends {
		models := b.Model
		if len(b.Models) > 0 {
			models = strings.Join(b.Models, ", ")
		}
		fmt.Fprintf(w, "  %s: adapter %s model %s", b.Name, b.Adapter, models)
		if b.Effort != "" {
			fmt.Fprintf(w, " effort %s", b.Effort)
		}
		fmt.Fprintln(w)
		if len(b.Quota) > 0 || b.QuotaGroup != "" || b.Reserve != 0 {
			fmt.Fprintf(w, "    quota: command %q group %q reserve %.2f\n", strings.Join(b.Quota, " "), b.QuotaGroup, b.Reserve)
		}
	}
	for _, caps := range []struct {
		label  string
		values map[string]int
	}{{"backend caps", s.BackendCaps}, {"seat caps", s.SeatCaps}, {"work caps", s.WorkCaps}} {
		if len(caps.values) == 0 {
			continue
		}
		fmt.Fprintf(w, "%s:\n", caps.label)
		for _, name := range slices.Sorted(maps.Keys(caps.values)) {
			fmt.Fprintf(w, "  %s: %d\n", name, caps.values[name])
		}
	}
}

func sortedKeys(m map[string][]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
