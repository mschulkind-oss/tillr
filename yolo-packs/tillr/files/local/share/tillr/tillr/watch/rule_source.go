package watch

import (
	"fmt"
	"maps"
	"slices"
	"time"
)

// Rule source types a [rule.source] or [source.<alias>] table may name.
const (
	RuleSourceTypeJSONL   = "jsonl"
	RuleSourceTypeLog     = "log"
	RuleSourceTypeGit     = "git"
	RuleSourceTypeProcess = "process"
	RuleSourceTypeCommand = "command"
	RuleSourceTypeTillr   = "tillr"
)

// RuleSource is the validated source a rule reads. Alias names the shared
// [source.<alias>] table the rule referenced, empty for an inline table or the
// implied tillr store source. Implicit is true when the rule named no
// [rule.source] and the load defaulted it to the tillr store source.
type RuleSource struct {
	Type     string
	Alias    string
	Implicit bool
	Config   map[string]any
}

// sourceKeyKinds lists, per source type, the keys the table accepts and the
// kind of value each holds.
var sourceKeyKinds = map[string]map[string]string{
	RuleSourceTypeJSONL:   {"path": "string", "kind_field": "string", "ts_field": "string", "max_scan_bytes": "int"},
	RuleSourceTypeLog:     {"path": "string", "match": "string", "line_kind": "string", "max_scan_bytes": "int"},
	RuleSourceTypeGit:     {"repo": "string"},
	RuleSourceTypeProcess: {"pid": "int", "pid_file": "string", "lock_file": "string", "poll_every": "duration"},
	RuleSourceTypeCommand: {"argv": "strings", "every": "duration", "timeout": "duration", "max_output_bytes": "int"},
	RuleSourceTypeTillr:   {"path": "string"},
}

// parseSourceAliases validates the top-level [source.<alias>] tables of a document.
func parseSourceAliases(raw any) (map[string]map[string]any, error) {
	if raw == nil {
		return nil, nil
	}
	tables, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("source: expected [source.<alias>] tables")
	}
	out := make(map[string]map[string]any, len(tables))
	for _, alias := range slices.Sorted(maps.Keys(tables)) {
		tbl, ok := tables[alias].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("source.%s: expected a table", alias)
		}
		if _, err := validateSourceTable(tbl); err != nil {
			return nil, fmt.Errorf("source.%s: %w", alias, err)
		}
		out[alias] = tbl
	}
	return out, nil
}

// resolveRuleSource validates a [rule.source] value, resolving
// `name = "<alias>"` against aliases (nil aliases accepts any name, for lint).
func resolveRuleSource(raw any, aliases map[string]map[string]any, checkAlias bool) (RuleSource, error) {
	tbl, ok := raw.(map[string]any)
	if !ok {
		return RuleSource{}, fmt.Errorf("expected a [rule.source] table")
	}
	if name, has := tbl["name"]; has {
		alias, ok := name.(string)
		if !ok || alias == "" {
			return RuleSource{}, fmt.Errorf("name: expected a non-empty source alias")
		}
		if len(tbl) != 1 {
			return RuleSource{}, fmt.Errorf("name: a [rule.source] that names an alias holds no other key")
		}
		if !checkAlias {
			return RuleSource{Alias: alias}, nil
		}
		target, found := aliases[alias]
		if !found {
			return RuleSource{}, fmt.Errorf("name: no [source.%s] table in this document", alias)
		}
		typ, _ := target["type"].(string)
		return RuleSource{Type: typ, Alias: alias, Config: configOf(target)}, nil
	}
	typ, err := validateSourceTable(tbl)
	if err != nil {
		return RuleSource{}, err
	}
	return RuleSource{Type: typ, Config: configOf(tbl)}, nil
}

func configOf(tbl map[string]any) map[string]any {
	cfg := cloneTable(tbl)
	delete(cfg, "type")
	return cfg
}

func validateSourceTable(tbl map[string]any) (string, error) {
	typ, ok := tbl["type"].(string)
	if !ok || typ == "" {
		return "", fmt.Errorf("type: expected jsonl, log, git, process, command or tillr")
	}
	kinds, known := sourceKeyKinds[typ]
	if !known {
		return "", fmt.Errorf("type: unknown source type %q (expected jsonl, log, git, process, command or tillr)", typ)
	}
	for _, key := range slices.Sorted(maps.Keys(tbl)) {
		if key == "type" {
			continue
		}
		kind, allowed := kinds[key]
		if !allowed {
			return "", fmt.Errorf("%s: unknown key for a %s source", key, typ)
		}
		if err := checkSourceValue(key, kind, tbl[key]); err != nil {
			return "", err
		}
	}
	required := map[string]string{RuleSourceTypeJSONL: "path", RuleSourceTypeLog: "path", RuleSourceTypeGit: "repo", RuleSourceTypeCommand: "argv"}
	if key := required[typ]; key != "" {
		if _, present := tbl[key]; !present {
			return "", fmt.Errorf("%s: required for a %s source", key, typ)
		}
	}
	if typ == RuleSourceTypeProcess {
		if text, ok := tbl["poll_every"].(string); ok {
			if d, _ := time.ParseDuration(text); d < MinProcessPollEvery {
				return "", fmt.Errorf("poll_every: %s is below the %s minimum", text, MinProcessPollEvery)
			}
		}
		n := 0
		for _, key := range []string{"pid", "pid_file", "lock_file"} {
			if _, present := tbl[key]; present {
				n++
			}
		}
		if n != 1 {
			return "", fmt.Errorf("pid: a process source names exactly one of pid, pid_file or lock_file")
		}
	}
	return typ, nil
}

func checkSourceValue(key, kind string, v any) error {
	switch kind {
	case "string":
		if s, ok := v.(string); !ok || s == "" {
			return fmt.Errorf("%s: expected a non-empty string", key)
		}
	case "int":
		if n, ok := v.(int64); !ok || n <= 0 {
			return fmt.Errorf("%s: expected a positive integer", key)
		}
	case "duration":
		s, ok := v.(string)
		if !ok {
			return fmt.Errorf("%s: expected a duration string such as \"2s\"", key)
		}
		if d, err := time.ParseDuration(s); err != nil || d <= 0 {
			return fmt.Errorf("%s: expected a positive duration such as \"2s\"", key)
		}
	case "strings":
		list, ok := v.([]any)
		if !ok || len(list) == 0 {
			return fmt.Errorf("%s: expected a non-empty list of strings", key)
		}
		for i, e := range list {
			if s, ok := e.(string); !ok || (i == 0 && s == "") {
				return fmt.Errorf("%s: invalid string at index %d", key, i)
			}
		}
	}
	return nil
}

// validRoleHandle reports whether s can name a delivery role: a non-empty run
// of ASCII letters, digits, '.', '_' or '-' that starts with a letter or digit.
func validRoleHandle(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		alnum := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
		if !alnum && (i == 0 || !(r == '.' || r == '_' || r == '-')) {
			return false
		}
	}
	return true
}
