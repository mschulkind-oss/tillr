package pack

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// ItemKind classifies a pack item discovered under a reserved pack directory.
type ItemKind string

const (
	// KindLoop is a loops/*.toml review-fix loop.
	KindLoop ItemKind = "loop"
	// KindEscalation is a [ladder.<id>] table in escalation/*.toml.
	KindEscalation ItemKind = "escalation"
	// KindHold is a [[holds]] entry in escalation/*.toml.
	KindHold ItemKind = "hold"
	// KindCheck is a checks/*.json mechanical check declaration.
	KindCheck ItemKind = "check"
	// KindWorkflow is a workflows/*.json workflow.
	KindWorkflow ItemKind = "workflow"
	// KindFragment is a template-fragments/* prompt fragment.
	KindFragment ItemKind = "fragment"
)

// Item is one pack-owned item addressed by its qualified name. Imported items
// are qualified as <binding>.<name>; repo-local items keep their bare name.
type Item struct {
	Kind      ItemKind       `json:"kind"`
	Name      string         `json:"name"`
	Qualified string         `json:"qualified"`
	Binding   string         `json:"binding,omitempty"`
	File      string         `json:"file"`
	Fields    map[string]any `json:"fields"`
}

var itemNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_@-]*$`)

// seatPolicyKeys are keys no pack item may carry. Backend, model, fallback-chain
// and quota-share policy belong to local seat policy (D-PDP1).
var seatPolicyKeys = map[string]bool{
	"backend":          true,
	"backends":         true,
	"default_backend":  true,
	"default_backends": true,
	"model":            true,
	"models":           true,
	"default_model":    true,
	"default_models":   true,
	"fallback_chain":   true,
	"fallback_chains":  true,
	"quota_share":      true,
	"quota_shares":     true,
}

// qualifyName returns the binding-qualified name for an item declared by a pack
// reached through binding ("" for the repo-local root pack).
func qualifyName(binding, name string) string {
	if binding == "" {
		return name
	}
	return binding + "." + name
}

// loadPackItems discovers every item in the pack rooted at fsys, names it under
// binding, fills unset fields from the pack's [defaults], and rejects seat-policy keys.
func loadPackItems(fsys fs.FS, binding, file string, m Manifest) ([]*Item, error) {
	var items []*Item
	seen := map[string]bool{}
	add := func(kind ItemKind, name, itemFile string, fields map[string]any) error {
		if !itemNamePattern.MatchString(name) {
			return fmt.Errorf("%s: %s item name %q is invalid", file, kind, name)
		}
		key := string(kind) + ":" + qualifyName(binding, name)
		if seen[key] {
			return fmt.Errorf("%s: duplicate %s item %q", file, kind, qualifyName(binding, name))
		}
		seen[key] = true
		if err := rejectSeatPolicy(file, itemFile, fields); err != nil {
			return err
		}
		items = append(items, &Item{
			Kind:      kind,
			Name:      name,
			Qualified: qualifyName(binding, name),
			Binding:   binding,
			File:      itemFile,
			Fields:    fields,
		})
		return nil
	}

	if err := loadLoopFiles(fsys, file, add); err != nil {
		return nil, err
	}
	if err := loadEscalationFiles(fsys, file, add); err != nil {
		return nil, err
	}
	if err := loadJSONItems(fsys, file, "checks", KindCheck, add); err != nil {
		return nil, err
	}
	if err := loadJSONItems(fsys, file, "workflows", KindWorkflow, add); err != nil {
		return nil, err
	}
	if err := loadWorkflowTOMLFiles(fsys, file, add); err != nil {
		return nil, err
	}
	if err := loadFragmentFiles(fsys, file, add); err != nil {
		return nil, err
	}
	for _, dir := range []string{"charter", "watch"} {
		if err := scanDirSeatPolicy(fsys, file, dir); err != nil {
			return nil, err
		}
	}
	applyDefaults(items, m.Defaults)
	return items, nil
}

type addFunc func(kind ItemKind, name, itemFile string, fields map[string]any) error

// readItemDir lists regular files directly under dir, sorted by name. A missing
// reserved directory is simply an empty set of items.
func readItemDir(fsys fs.FS, dir string) ([]fs.DirEntry, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var files []fs.DirEntry
	for _, e := range entries {
		if !e.IsDir() {
			files = append(files, e)
		}
	}
	return files, nil
}

func loadLoopFiles(fsys fs.FS, file string, add addFunc) error {
	entries, err := readItemDir(fsys, "loops")
	if err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	for _, e := range entries {
		if path.Ext(e.Name()) != ".toml" {
			continue
		}
		itemFile := "loops/" + e.Name()
		doc, err := readTOMLDoc(fsys, file, itemFile)
		if err != nil {
			return err
		}
		name := strings.TrimSuffix(e.Name(), ".toml")
		if w, ok := doc["workflow"].(string); ok && w != "" {
			name = w
		}
		if err := add(KindLoop, name, itemFile, doc); err != nil {
			return err
		}
	}
	return nil
}

func loadEscalationFiles(fsys fs.FS, file string, add addFunc) error {
	entries, err := readItemDir(fsys, "escalation")
	if err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	for _, e := range entries {
		if path.Ext(e.Name()) != ".toml" {
			continue
		}
		itemFile := "escalation/" + e.Name()
		doc, err := readTOMLDoc(fsys, file, itemFile)
		if err != nil {
			return err
		}
		if err := rejectSeatPolicy(file, itemFile, doc); err != nil {
			return err
		}
		ladders, _ := doc["ladder"].(map[string]any)
		ids := make([]string, 0, len(ladders))
		for id := range ladders {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			ladder, ok := ladders[id].(map[string]any)
			if !ok {
				return fmt.Errorf("%s: ladder.%s must be a table", file, id)
			}
			if err := add(KindEscalation, id, itemFile, ladder); err != nil {
				return err
			}
		}
		holds, _ := doc["holds"].([]any)
		for _, h := range holds {
			hold, ok := h.(map[string]any)
			if !ok {
				return fmt.Errorf("%s: holds entries must be tables", file)
			}
			id, _ := hold["id"].(string)
			if err := add(KindHold, id, itemFile, hold); err != nil {
				return err
			}
		}
	}
	return nil
}

func loadJSONItems(fsys fs.FS, file, dir string, kind ItemKind, add addFunc) error {
	entries, err := readItemDir(fsys, dir)
	if err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	for _, e := range entries {
		if path.Ext(e.Name()) != ".json" {
			continue
		}
		itemFile := dir + "/" + e.Name()
		raw, err := fs.ReadFile(fsys, itemFile)
		if err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		var fields map[string]any
		if err := json.Unmarshal(raw, &fields); err != nil {
			return fmt.Errorf("%s: %s: %w", file, itemFile, err)
		}
		if fields == nil {
			fields = map[string]any{}
		}
		name := strings.TrimSuffix(e.Name(), ".json")
		if err := add(kind, name, itemFile, fields); err != nil {
			return err
		}
	}
	return nil
}

func loadWorkflowTOMLFiles(fsys fs.FS, file string, add addFunc) error {
	entries, err := readItemDir(fsys, "workflows")
	if err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	for _, e := range entries {
		if path.Ext(e.Name()) != ".toml" {
			continue
		}
		itemFile := "workflows/" + e.Name()
		doc, err := readTOMLDoc(fsys, file, itemFile)
		if err != nil {
			return err
		}
		name := strings.TrimSuffix(e.Name(), ".toml")
		if err := add(KindWorkflow, name, itemFile, doc); err != nil {
			return err
		}
	}
	return nil
}

func loadFragmentFiles(fsys fs.FS, file string, add addFunc) error {
	entries, err := readItemDir(fsys, "template-fragments")
	if err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	for _, e := range entries {
		itemFile := "template-fragments/" + e.Name()
		name := strings.TrimSuffix(e.Name(), path.Ext(e.Name()))
		if err := add(KindFragment, name, itemFile, map[string]any{"path": itemFile}); err != nil {
			return err
		}
	}
	return nil
}

func readTOMLDoc(fsys fs.FS, file, itemFile string) (map[string]any, error) {
	raw, err := fs.ReadFile(fsys, itemFile)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	doc := map[string]any{}
	if err := toml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("%s: %s: %w", file, itemFile, err)
	}
	return doc, nil
}

// applyDefaults fills fields a pack item leaves unset from the pack's [defaults].
// Explicitly declared item fields are never overwritten.
func applyDefaults(items []*Item, d Defaults) {
	for _, it := range items {
		switch it.Kind {
		case KindLoop, KindWorkflow:
			setIfAbsent(it.Fields, "check_timeout", d.CheckTimeout, d.CheckTimeout != "")
			setIfAbsent(it.Fields, "append_fragments", d.AppendFragments, len(d.AppendFragments) > 0)
			if d.InfraRetryMax != nil {
				setIfAbsent(it.Fields, "infra_retry_max", *d.InfraRetryMax, true)
			}
			if d.MalformedRetryMax != nil {
				setIfAbsent(it.Fields, "malformed_retry_max", *d.MalformedRetryMax, true)
			}
		case KindCheck:
			setIfAbsent(it.Fields, "timeout", d.CheckTimeout, d.CheckTimeout != "")
		}
	}
}

func setIfAbsent(fields map[string]any, key string, value any, ok bool) {
	if !ok {
		return
	}
	if _, present := fields[key]; !present {
		fields[key] = value
	}
}

// rejectSeatPolicy refuses any item field whose key names local seat policy.
// normalizeSeatKey folds case, surrounding space and hyphens so hyphenated and
// plural spellings of seat-policy keys are caught too.
func normalizeSeatKey(k string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(k)), "-", "_")
}

// scanDirSeatPolicy refuses seat-policy keys in every JSON or TOML document under
// a reserved pack directory that carries no discovered items (charter, watch).
func scanDirSeatPolicy(fsys fs.FS, file, dir string) error {
	if _, err := fs.Stat(fsys, dir); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return fs.WalkDir(fsys, dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		if d.IsDir() {
			return nil
		}
		var doc any
		switch path.Ext(p) {
		case ".json":
			raw, err := fs.ReadFile(fsys, p)
			if err != nil {
				return fmt.Errorf("%s: %w", file, err)
			}
			if err := json.Unmarshal(raw, &doc); err != nil {
				return fmt.Errorf("%s: %s: %w", file, p, err)
			}
		case ".toml":
			m, err := readTOMLDoc(fsys, file, p)
			if err != nil {
				return err
			}
			doc = m
		default:
			return nil
		}
		return rejectSeatPolicy(file, p, doc)
	})
}

func rejectSeatPolicy(file, itemFile string, v any) error {
	switch t := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if seatPolicyKeys[normalizeSeatKey(k)] {
				return fmt.Errorf("%s: %s sets %q, which overrides local seat policy; packs name capability seats only (D-PDP1)", file, itemFile, k)
			}
			if err := rejectSeatPolicy(file, itemFile, t[k]); err != nil {
				return err
			}
		}
	case []any:
		for _, x := range t {
			if err := rejectSeatPolicy(file, itemFile, x); err != nil {
				return err
			}
		}
	}
	return nil
}
