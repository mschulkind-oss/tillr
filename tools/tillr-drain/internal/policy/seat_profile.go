package policy

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

// SeatProfileSelection is the JSON value stored under key 'seat_profile' in
// drain_runtime_config. Named profiles store no path so host and jail processes
// each resolve names against their own <config-dir>.
type SeatProfileSelection struct {
	Profile  string   `json:"profile"`
	Profiles []string `json:"profiles"`
	Path     string   `json:"path"`
}

// MarshalJSON encodes the three canonical shapes:
//   - {"profile":"<name>"} for one named profile
//   - {"profiles":["<name>",...]} for an ordered list
//   - {"profile":"","path":"<abs-path>"} for --file
func (s SeatProfileSelection) MarshalJSON() ([]byte, error) {
	if s.Path != "" {
		return json.Marshal(struct {
			Profile string `json:"profile"`
			Path    string `json:"path"`
		}{Profile: "", Path: s.Path})
	}
	if len(s.Profiles) > 1 {
		return json.Marshal(struct {
			Profiles []string `json:"profiles"`
		}{Profiles: s.Profiles})
	}
	if len(s.Profiles) == 1 {
		return json.Marshal(struct {
			Profile string `json:"profile"`
		}{Profile: s.Profiles[0]})
	}
	if s.Profile != "" {
		return json.Marshal(struct {
			Profile string `json:"profile"`
		}{Profile: s.Profile})
	}
	return []byte("{}"), nil
}

// IsZero reports whether no selection is set.
func (s SeatProfileSelection) IsZero() bool {
	return s.Profile == "" && len(s.Profiles) == 0 && s.Path == ""
}

// Names returns the ordered profile names for a named selection, or nil for --file.
func (s SeatProfileSelection) Names() []string {
	if s.Path != "" {
		return nil
	}
	if len(s.Profiles) > 0 {
		return append([]string(nil), s.Profiles...)
	}
	if s.Profile != "" {
		return []string{s.Profile}
	}
	return nil
}

// Equal reports whether two selections represent the same target.
func (s SeatProfileSelection) Equal(other SeatProfileSelection) bool {
	if s.Path != "" || other.Path != "" {
		return s.Path == other.Path && s.Profile == other.Profile && len(s.Profiles) == 0 && len(other.Profiles) == 0
	}
	return slices.Equal(s.Names(), other.Names())
}

// Display returns a human-readable summary of the selection.
func (s SeatProfileSelection) Display() string {
	if s.IsZero() {
		return "(none)"
	}
	if s.Path != "" {
		return s.Path
	}
	if names := s.Names(); len(names) > 0 {
		return strings.Join(names, ",")
	}
	return "(none)"
}

// DecodeSeatProfile parses and validates a seat_profile JSON document.
func DecodeSeatProfile(raw []byte) (SeatProfileSelection, error) {
	var sel SeatProfileSelection
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&sel); err != nil {
		return SeatProfileSelection{}, drainmodel.Usagef("invalid seat_profile %q: %v", strings.TrimSpace(string(raw)), err)
	}
	if dec.More() {
		return SeatProfileSelection{}, drainmodel.Usagef("invalid seat_profile %q: trailing data", strings.TrimSpace(string(raw)))
	}
	switch {
	case sel.Path != "":
		if sel.Profile != "" || len(sel.Profiles) > 0 {
			return SeatProfileSelection{}, drainmodel.Usagef("invalid seat_profile: \"path\" cannot be combined with \"profile\" or \"profiles\"")
		}
		if !filepath.IsAbs(sel.Path) {
			return SeatProfileSelection{}, drainmodel.Usagef("invalid seat_profile path %q: must be an absolute path", sel.Path)
		}
		sel.Path = filepath.Clean(sel.Path)
	case len(sel.Profiles) > 0:
		if sel.Profile != "" {
			return SeatProfileSelection{}, drainmodel.Usagef("invalid seat_profile: set either \"profile\" or \"profiles\", not both")
		}
		seen := make(map[string]bool, len(sel.Profiles))
		for i, name := range sel.Profiles {
			if !settings.ValidProfileName(name) {
				return SeatProfileSelection{}, drainmodel.Usagef("invalid seat_profile profiles[%d] %q: expected [a-z0-9][a-z0-9_-]*", i, name)
			}
			if seen[name] {
				return SeatProfileSelection{}, drainmodel.Usagef("invalid seat_profile: duplicate profile %q", name)
			}
			seen[name] = true
		}
		if len(sel.Profiles) == 1 {
			sel.Profile = sel.Profiles[0]
			sel.Profiles = nil
		}
	case sel.Profile != "":
		if !settings.ValidProfileName(sel.Profile) {
			return SeatProfileSelection{}, drainmodel.Usagef("invalid seat_profile profile %q: expected [a-z0-9][a-z0-9_-]*", sel.Profile)
		}
	default:
		return SeatProfileSelection{}, drainmodel.Usagef("invalid seat_profile: empty selection")
	}
	return sel, nil
}

// ReadSeatProfile reads the 'seat_profile' row from drain_runtime_config in storePath.
// Missing store files, missing tables, or absent rows return found=false and nil error.
func ReadSeatProfile(ctx context.Context, storePath string) (SeatProfileSelection, bool, error) {
	if storePath == "" {
		return SeatProfileSelection{}, false, nil
	}
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || os.IsNotExist(err) {
			return SeatProfileSelection{}, false, nil
		}
		return SeatProfileSelection{}, false, err
	}
	defer s.Close()
	var raw string
	var found bool
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var exists bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='drain_runtime_config')`).Scan(&exists); err != nil || !exists {
			return err
		}
		err := r.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key='seat_profile'`).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		return nil
	})
	if err != nil || !found {
		return SeatProfileSelection{}, false, err
	}
	sel, err := DecodeSeatProfile([]byte(raw))
	if err != nil {
		return SeatProfileSelection{}, true, err
	}
	return sel, true, nil
}

// ResolveSeatProfileSelection resolves a SeatProfileSelection to file path(s).
func ResolveSeatProfileSelection(configDir string, sel SeatProfileSelection) (ref string, names, refs []string, err error) {
	if sel.Path != "" {
		clean := filepath.Clean(sel.Path)
		if !filepath.IsAbs(clean) {
			return "", nil, nil, drainmodel.Usagef("seat_profile path %q must be absolute", sel.Path)
		}
		return clean, nil, nil, nil
	}
	names = sel.Names()
	if len(names) == 0 {
		return "", nil, nil, drainmodel.Usagef("seat_profile names no profile or path")
	}
	if configDir == "" {
		return "", nil, nil, drainmodel.Usagef("cannot resolve seat_profile %q: configuration directory is unknown", strings.Join(names, ","))
	}
	refs = make([]string, len(names))
	for i, name := range names {
		if !settings.ValidProfileName(name) {
			return "", nil, nil, drainmodel.Usagef("profile %q: invalid profile name (must match [a-z0-9][a-z0-9_-]*)", name)
		}
		candidate := filepath.Join(configDir, "backend-policy."+name+".json")
		info, statErr := os.Stat(candidate)
		if statErr != nil {
			if os.IsNotExist(statErr) {
				existing := listProfileNamesInDir(configDir)
				if len(existing) == 0 {
					return "", nil, nil, drainmodel.Usagef("profile %q not found in %s (no profiles exist)", name, configDir)
				}
				return "", nil, nil, drainmodel.Usagef("profile %q not found in %s (available profiles: %s)", name, configDir, strings.Join(existing, ", "))
			}
			return "", nil, nil, drainmodel.Usagef("reading profile %q (%s): %v", name, candidate, statErr)
		}
		if info.IsDir() {
			return "", nil, nil, drainmodel.Usagef("profile %q (%s) is a directory, not a file", name, candidate)
		}
		refs[i] = candidate
	}
	return refs[0], names, refs, nil
}

func listProfileNamesInDir(configDir string) []string {
	entries, err := os.ReadDir(configDir)
	if err != nil {
		return nil
	}
	var names []string
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "backend-policy.") || !strings.HasSuffix(name, ".json") || len(name) <= len("backend-policy.")+len(".json") {
			continue
		}
		mid := strings.TrimSuffix(strings.TrimPrefix(name, "backend-policy."), ".json")
		if !settings.ValidProfileName(mid) {
			continue
		}
		if info, err := os.Stat(filepath.Join(configDir, name)); err == nil && !info.IsDir() {
			names = append(names, mid)
		}
	}
	sort.Strings(names)
	return names
}

// ResolveConfigDir returns the per-user tillr configuration directory.
func ResolveConfigDir() (string, error) {
	if dir := os.Getenv("TILLR_CONFIG_DIR"); dir != "" {
		if !filepath.IsAbs(dir) {
			return "", drainmodel.Usagef("TILLR_CONFIG_DIR=%q must be an absolute path", dir)
		}
		return filepath.Clean(dir), nil
	}
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" && filepath.IsAbs(xdg) {
		return filepath.Join(xdg, "tillr"), nil
	}
	home := os.Getenv("HOME")
	if home == "" {
		return "", drainmodel.Usagef("cannot resolve tillr configuration directory: HOME is not set")
	}
	return filepath.Join(home, ".config", "tillr"), nil
}

// HoldError wraps a held profile refusal with its structured Hold metadata.
type HoldError struct {
	Target string
	Hold   ProfileHold
}

func (e *HoldError) Error() string {
	return fmt.Sprintf("%s is held: %s", e.Target, e.Hold.Reason)
}
