package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr/settings"
)

// Sources the two per-user fallback rungs report (D-DSP15), between the environment and
// <root>/config/tillr/backend-policy.json.
const (
	sourceOperator     = "operator"
	sourceUserDefault  = "user-default"
	sourceSoleProfile  = "sole-profile"
	userDefaultFile    = "drain.json"
	rungCountForReport = 7
)

// rungNames lists the lookup rungs from highest to lowest, indexed by rungIndex.
var rungNames = [rungCountForReport]string{
	"command line (--policy, --profiles, --profile)",
	"stored selection (seat_profile in drain_runtime_config)",
	".tillr.toml ([drain] policy, profiles, profile)",
	"environment (TILLR_DRAIN_POLICY, TILLR_DRAIN_PROFILES, TILLR_DRAIN_PROFILE)",
	"<config-dir>/" + userDefaultFile,
	"sole profile in <config-dir>",
	"<root>/config/tillr/backend-policy.json",
}

func rungIndex(source string) int {
	switch source {
	case sourceOption:
		return 0
	case sourceOperator:
		return 1
	case sourceSettings:
		return 2
	case sourceEnv:
		return 3
	case sourceUserDefault:
		return 4
	case sourceSoleProfile:
		return 5
	}
	return 6
}

// skippedRungs names the rungs above the one that chose the policy: each named nothing.
func skippedRungs(source string) []string {
	return append([]string(nil), rungNames[:rungIndex(source)]...)
}

// withRungReport appends the per-rung findings to a refusal, so an operator sees every
// place the resolver looked (D-DSP16). stop is the rung that refused, or -1 when every
// rung was consulted and none named a usable policy. Rungs above stop report found[i]
// (or that they name nothing); stop is marked; rungs below it were never consulted.
func withRungReport(err error, stop int, found map[int]string) error {
	var b strings.Builder
	b.WriteString(err.Error())
	b.WriteString("\nrungs checked, highest first:")
	for i, name := range rungNames {
		what := found[i]
		switch {
		case stop >= 0 && i > stop:
			what = "not consulted"
		case i == stop:
			what = "refused: the rung names something unusable (see above)"
		case what == "":
			what = "names nothing"
		}
		fmt.Fprintf(&b, "\n  %d. %s: %s", i+1, name, what)
	}
	return drain.Usagef("%s", b.String())
}

// activeUpperRung is the rung resolveUpperRungs acted on (and so failed on) given the
// settings it saw: the highest of the command line, .tillr.toml and the environment
// that sets anything.
func activeUpperRung(explicit map[string]bool, s settings.Settings) int {
	if explicit["policy"] || explicit["profile"] || explicit["profiles"] {
		return 0
	}
	if s.Drain.PolicySet || s.Drain.ProfilesSet || s.Drain.Profile != "" {
		return 2
	}
	return 3
}

// refuseHeldOrExample loads each chosen policy and refuses a held or example one. A policy
// that does not load is left for the loader's own diagnostic.
func refuseHeldOrExample(root string, ref string, names, refs []string) error {
	if len(refs) == 0 {
		if p, err := drain.LoadPolicyAt(root, ref); err == nil && p != nil {
			return p.RefuseDispatch("policy " + ref)
		}
		return nil
	}
	for i, r := range refs {
		if p, err := drain.LoadPolicyAt(root, r); err == nil && p != nil {
			if err := p.RefuseDispatch(fmt.Sprintf("profile %q", names[i])); err != nil {
				return err
			}
		}
	}
	return nil
}

// policyStartLine is the stderr line naming the policy the loop took, the rung that
// chose it, and the rungs above it that named nothing.
func policyStartLine(ref, source, detail string, skipped []string) string {
	by := source
	if detail != "" {
		by += " " + detail
	}
	line := fmt.Sprintf("loop: policy %s chosen by %s", ref, by)
	if len(skipped) == 0 {
		return line + "; skipped rungs: none"
	}
	return line + "; skipped rungs: " + strings.Join(skipped, "; ")
}

type userDefault struct {
	Profile       string   `json:"profile,omitempty"`
	Profiles      []string `json:"profiles,omitempty"`
	Lanes         *int     `json:"lanes,omitempty"`
	OrdinaryLanes *int     `json:"ordinary_lanes,omitempty"`
	ExpressLanes  *int     `json:"express_lanes,omitempty"`
}

func readUserDefault(configDir string) (path string, doc userDefault, present bool, err error) {
	path = filepath.Join(configDir, userDefaultFile)
	raw, readErr := os.ReadFile(path)
	if os.IsNotExist(readErr) {
		return path, userDefault{}, false, nil
	}
	if readErr != nil {
		return path, userDefault{}, false, drain.Usagef("reading %s: %v", path, readErr)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return path, userDefault{}, false, drain.Usagef("%s is not valid JSON: %v", path, err)
	}
	if doc.Lanes != nil && doc.OrdinaryLanes != nil {
		return path, userDefault{}, false, drain.Usagef("%s sets both \"lanes\" and \"ordinary_lanes\"; set one", path)
	}
	for key, value := range map[string]*int{
		"lanes": doc.Lanes, "ordinary_lanes": doc.OrdinaryLanes, "express_lanes": doc.ExpressLanes,
	} {
		if value != nil && *value < 0 {
			return path, userDefault{}, false, drain.Usagef("%s %s: expected a nonnegative integer", path, key)
		}
	}
	return path, doc, true, nil
}

func (d userDefault) ordinaryLanes() *int {
	if d.OrdinaryLanes != nil {
		return d.OrdinaryLanes
	}
	return d.Lanes
}

// resolveUserDefaultRung reads <config-dir>/drain.json. ok is false when the file is
// absent or only sets lane defaults (the rung is skipped); any other problem is a refusal.
func resolveUserDefaultRung(root, configDir string) (names, refs []string, ok bool, err error) {
	path, doc, present, err := readUserDefault(configDir)
	if err != nil || !present {
		return nil, nil, false, err
	}
	switch {
	case doc.Profile != "" && len(doc.Profiles) > 0:
		return nil, nil, false, drain.Usagef("%s sets both \"profile\" and \"profiles\"; set one", path)
	case doc.Profile != "":
		if !settings.ValidProfileName(doc.Profile) {
			return nil, nil, false, drain.Usagef("%s profile %q: expected a valid profile name matching [a-z0-9][a-z0-9_-]*", path, doc.Profile)
		}
		names = []string{doc.Profile}
	case len(doc.Profiles) > 0:
		names, err = drain.ParseProfileList(strings.Join(doc.Profiles, ","))
		if err != nil {
			return nil, nil, false, drain.Usagef("%s profiles: %v", path, err)
		}
	default:
		if doc.ordinaryLanes() != nil || doc.ExpressLanes != nil {
			return nil, nil, false, nil
		}
		return nil, nil, false, drain.Usagef("%s names no \"profile\" or \"profiles\" and sets no lane defaults", path)
	}
	refs, err = drain.ResolveProfilePaths(names)
	if err != nil {
		return nil, nil, false, drain.Usagef("%s: %v", path, err)
	}
	for i, ref := range refs {
		p, err := drain.LoadPolicyAt(root, ref)
		if err != nil {
			return nil, nil, false, drain.Usagef("%s profile %q: %v", path, names[i], err)
		}
		if err := p.RefuseDispatch(fmt.Sprintf("profile %q", names[i])); err != nil {
			return nil, nil, false, drain.Usagef("%s: %v", path, err)
		}
	}
	return names, refs, true, nil
}

// resolveSoleProfileRung selects the one valid, non-held, non-example profile in
// configDir. It reports what it found; ok is false unless exactly one qualifies.
func resolveSoleProfileRung(root, configDir string) (name, ref, found string, ok bool) {
	all, err := drain.ListProfileNames(configDir)
	if err != nil {
		return "", "", fmt.Sprintf("cannot read %s: %v", configDir, err), false
	}
	var ready []string
	for _, n := range all {
		p, err := drain.LoadPolicyAt(root, filepath.Join(configDir, "backend-policy."+n+".json"))
		if err != nil || p == nil || p.Hold != nil || p.Example {
			continue
		}
		ready = append(ready, n)
	}
	switch len(ready) {
	case 1:
		return ready[0], filepath.Join(configDir, "backend-policy."+ready[0]+".json"), "", true
	case 0:
		return "", "", fmt.Sprintf("%d profile file(s) in %s, none ready", len(all), configDir), false
	}
	return "", "", fmt.Sprintf("%d ready profiles in %s (%s); choose one", len(ready), configDir, strings.Join(ready, ", ")), false
}

// resolveFallbackRungs walks the two per-user rungs below the environment. handled is
// false when neither names a policy. found carries what each rung saw, for the report.
func resolveFallbackRungs(root string) (ref string, names, refs []string, source string, handled bool, found map[int]string, err error) {
	found = map[int]string{}
	configDir, cdErr := drain.ResolveConfigDir()
	if cdErr != nil {
		found[4] = cdErr.Error()
		found[5] = cdErr.Error()
		return "", nil, nil, "", false, found, nil
	}
	names, refs, ok, err := resolveUserDefaultRung(root, configDir)
	if err != nil {
		found[4] = err.Error()
		return "", nil, nil, "", false, found, err
	}
	if ok {
		return refs[0], names, refs, sourceUserDefault, true, found, nil
	}
	found[4] = filepath.Join(configDir, userDefaultFile) + " is absent"
	name, soleRef, what, ok := resolveSoleProfileRung(root, configDir)
	if ok {
		return soleRef, []string{name}, []string{soleRef}, sourceSoleProfile, true, found, nil
	}
	found[5] = what
	return "", nil, nil, "", false, found, nil
}
