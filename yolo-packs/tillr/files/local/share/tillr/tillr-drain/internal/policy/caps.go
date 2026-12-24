package policy

import (
	"os"
	"path/filepath"
	"sort"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-item/item"
)

// The three cap maps a policy file and the store's drain_runtime_config both use. Each
// maps a declared key to a cap: a positive number holds new claims at that count, zero
// pauses new claims on the key, and an absent key is uncapped (docs/design/tillr-live-drain-config.md §4.2).
const (
	BackendCapsKey = "backend_caps"
	SeatCapsKey    = "seat_caps"
	WorkCapsKey    = "work_caps"
)

// CheckCapName is the one declared-name check for cap keys. The policy load and the
// `tillr drain alloc` face both call it, so a name one accepts the other accepts.
//
// mapName is one of the cap-map constants. A backend must be in the policy's backends; a
// seat must be mapped by the policy or listed in its seat purposes or read-only seats (which
// carry the seat catalog when the checkout has one); a work key must be `fixer`, `mechanic`,
// or a workflow reference `name@vN`. A workflow reference is checked against the checkout
// only when root is non-empty: it must have a file at config/tillr/workflows/<name>.json.
// With an empty root only the form of the reference is checked.
func CheckCapName(p Policy, mapName, name, root string) error {
	switch mapName {
	case BackendCapsKey:
		if _, ok := p.Backends[name]; ok {
			return nil
		}
		return drainmodel.Usagef("%s names backend %q, which the policy does not declare: want one of %v", mapName, name, BackendNames(p.Backends))
	case SeatCapsKey:
		if _, ok := p.Seats[name]; ok {
			return nil
		}
		if _, ok := p.SeatPurposes[name]; ok {
			return nil
		}
		if contains(p.ReadOnlySeats, name) {
			return nil
		}
		return drainmodel.Usagef("%s names seat %q, which the policy does not map and the seat catalog does not declare", mapName, name)
	case WorkCapsKey:
		if name == "fixer" || name == "mechanic" {
			return nil
		}
		if !item.WorkflowRefValid(name) {
			return drainmodel.Usagef("%s names %q, which is not fixer, mechanic or a name@vN workflow", mapName, name)
		}
		if root == "" {
			return nil
		}
		if _, err := os.Stat(filepath.Join(root, "config", "tillr", "workflows", name+".json")); err != nil {
			return drainmodel.Usagef("%s names workflow %q, which this checkout does not define (no config/tillr/workflows/%s.json)", mapName, name, name)
		}
		return nil
	}
	return drainmodel.Usagef("%q is not a cap map: want %s, %s or %s", mapName, BackendCapsKey, SeatCapsKey, WorkCapsKey)
}

// CheckCaps refuses a negative cap or an undeclared key in any of the three baseline cap
// maps. root is the checkout that a work key's workflow must exist in; pass "" to check
// only the form of workflow names.
func (p Policy) CheckCaps(root string) error {
	maps := []struct {
		name string
		caps map[string]int
	}{{BackendCapsKey, p.BackendCaps}, {SeatCapsKey, p.SeatCaps}, {WorkCapsKey, p.WorkCaps}}
	for _, m := range maps {
		names := make([]string, 0, len(m.caps))
		for name := range m.caps {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			if m.caps[name] < 0 {
				return drainmodel.Usagef("%s cap for %q must be zero or more, got %d", m.name, name, m.caps[name])
			}
			if err := CheckCapName(p, m.name, name, root); err != nil {
				return err
			}
		}
	}
	return nil
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
