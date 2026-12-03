package settings

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// ResolvedLaneEnv is one [lanes.env] entry after single-pass caller-environment
// interpolation (D-LEV4).
type ResolvedLaneEnv struct {
	Name         string
	Value        string
	SkippedUnset bool
	MissingVar   string
}

type laneEnvPart struct {
	literal    string
	varName    string
	hasDefault bool
	defVal     string
}

// ReadLaneEnv reads only <root>/.tillr.toml's [lanes.env] table and returns it, or nil
// when the file, [lanes], or [lanes.env] is absent or empty. Every other table and key
// is ignored so tillr-run can launch even while another key in .tillr.toml is newer than
// the running binary; unreadable or malformed files, non-table [lanes]/[lanes.env],
// non-string values, and invalid variable names or interpolation syntax refuse.
func ReadLaneEnv(root string) (map[string]string, error) {
	path := filepath.Join(root, ".tillr.toml")
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s: expected a readable settings file: %w", path, err)
	}
	return ParseLaneEnv(path, raw)
}

// ParseLaneEnv is ReadLaneEnv over bytes already read; path only names the file in
// refusals.
func ParseLaneEnv(path string, raw []byte) (map[string]string, error) {
	var tables map[string]any
	if err := toml.Unmarshal(raw, &tables); err != nil {
		return nil, fmt.Errorf("%s: expected valid TOML: %w", path, err)
	}
	lanes, present := tables["lanes"]
	if !present {
		return nil, nil
	}
	values, ok := lanes.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: lanes: expected a table", path)
	}
	value, present := values["env"]
	if !present {
		return nil, nil
	}
	return parseLaneEnv(path, value)
}

func parseLaneEnv(path string, value any) (map[string]string, error) {
	rawMap, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: lanes.env: expected a table", path)
	}
	if len(rawMap) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(rawMap))
	for _, key := range keys(rawMap) {
		if err := ValidateLaneEnvKey(key); err != nil {
			return nil, fmt.Errorf("%s: lanes.env.%s: %w", path, key, err)
		}
		str, ok := rawMap[key].(string)
		if !ok {
			return nil, fmt.Errorf("%s: lanes.env.%s: expected a string value", path, key)
		}
		if strings.ContainsRune(str, 0) {
			return nil, fmt.Errorf("%s: lanes.env.%s: must not contain NUL bytes", path, key)
		}
		if _, err := parseLaneEnvTemplate(str); err != nil {
			return nil, fmt.Errorf("%s: lanes.env.%s: %w", path, key, err)
		}
		out[key] = str
	}
	return out, nil
}

// ValidateLaneEnvKey checks that key is a valid POSIX environment variable identifier
// and does not name any reserved Tillr, scratch, shell, Git, or credential variable
// (D-LEV3).
func ValidateLaneEnvKey(key string) error {
	if !isValidEnvIdent(key) {
		return fmt.Errorf("expected a valid environment variable identifier matching ^[A-Za-z_][A-Za-z0-9_]*$")
	}
	upper := strings.ToUpper(key)
	if upper == "YOLO_DURABLE_DIR" {
		return fmt.Errorf("forbidden lane env variable %q: cannot override the per-run scratch directory; expose \"${YOLO_DURABLE_DIR}\" under a second repository-chosen variable name instead", key)
	}
	switch upper {
	case "PATH", "BASH_ENV", "ENV", "CDPATH", "IFS", "SHELLOPTS", "BASHOPTS",
		"HOME", "TMPDIR", "GOTMPDIR", "PI_CODING_AGENT_DIR",
		"GITHUB_TOKEN", "GH_TOKEN":
		return fmt.Errorf("forbidden lane env variable %q: reserved runtime or credential name", key)
	}
	for _, prefix := range []string{
		"TILLR_", "__TILLR_", "BOARD_DRAIN_",
		"GIT_",
		"LD_", "DYLD_",
		"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_BEARER_TOKEN_BEDROCK",
		"COPILOT_",
	} {
		if strings.HasPrefix(upper, prefix) {
			return fmt.Errorf("forbidden lane env variable %q: reserved prefix %s*", key, prefix)
		}
	}
	for _, substr := range []string{"_API_KEY", "_SECRET", "_TOKEN", "_PASSWORD", "_PASSWD"} {
		if strings.Contains(upper, substr) {
			return fmt.Errorf("forbidden lane env variable %q: credential-shaped name (*%s*)", key, substr)
		}
	}
	return nil
}

// ValidateLaneEnvSource checks that a ${VAR} interpolation source name is a valid
// identifier and does not reference Tillr runtime markers or credentials (D-LEV4).
func ValidateLaneEnvSource(key string) error {
	if !isValidEnvIdent(key) {
		return fmt.Errorf("expected a valid environment variable identifier in ${...}")
	}
	upper := strings.ToUpper(key)
	switch upper {
	case "GITHUB_TOKEN", "GH_TOKEN":
		return fmt.Errorf("forbidden interpolation source %q: credential variable", key)
	}
	for _, prefix := range []string{
		"TILLR_", "__TILLR_",
		"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_BEARER_TOKEN_BEDROCK",
		"COPILOT_",
	} {
		if strings.HasPrefix(upper, prefix) {
			return fmt.Errorf("forbidden interpolation source %q: reserved prefix %s*", key, prefix)
		}
	}
	for _, substr := range []string{"_API_KEY", "_SECRET", "_TOKEN", "_PASSWORD", "_PASSWD"} {
		if strings.Contains(upper, substr) {
			return fmt.Errorf("forbidden interpolation source %q: credential-shaped name (*%s*)", key, substr)
		}
	}
	return nil
}

func isValidEnvIdent(name string) bool {
	if len(name) == 0 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isLetter := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isLetter {
			return false
		}
		if !isLetter && !isDigit {
			return false
		}
	}
	return true
}

func parseLaneEnvTemplate(raw string) ([]laneEnvPart, error) {
	if strings.ContainsRune(raw, '`') {
		return nil, fmt.Errorf("backticks are not permitted in lanes.env values")
	}
	var parts []laneEnvPart
	var lit strings.Builder
	flushLit := func() {
		if lit.Len() > 0 {
			parts = append(parts, laneEnvPart{literal: lit.String()})
			lit.Reset()
		}
	}
	for i := 0; i < len(raw); {
		if raw[i] != '$' {
			lit.WriteByte(raw[i])
			i++
			continue
		}
		if i+1 >= len(raw) {
			return nil, fmt.Errorf("unescaped trailing '$' in lanes.env value (use '$$' for a literal dollar sign)")
		}
		if raw[i+1] == '$' {
			lit.WriteByte('$')
			i += 2
			continue
		}
		if raw[i+1] != '{' {
			return nil, fmt.Errorf("bare '$VAR' or '$(...)' is not permitted in lanes.env values (use ${VAR}, ${VAR:-default}, or '$$')")
		}
		flushLit()
		j := i + 2
		for j < len(raw) && raw[j] != '}' && raw[j] != ':' {
			j++
		}
		if j >= len(raw) {
			return nil, fmt.Errorf("unclosed '${' in lanes.env value")
		}
		varName := raw[i+2 : j]
		if err := ValidateLaneEnvSource(varName); err != nil {
			return nil, err
		}
		if raw[j] == '}' {
			parts = append(parts, laneEnvPart{varName: varName})
			i = j + 1
			continue
		}
		if j+1 >= len(raw) || raw[j+1] != '-' {
			return nil, fmt.Errorf("unsupported interpolation operator in '${%s...}' (only ${VAR} and ${VAR:-default} are permitted)", varName)
		}
		var def strings.Builder
		d := j + 2
		closed := false
		for d < len(raw) {
			if raw[d] == '}' {
				closed = true
				break
			}
			if raw[d] == '$' {
				if d+1 < len(raw) && raw[d+1] == '$' {
					def.WriteByte('$')
					d += 2
					continue
				}
				return nil, fmt.Errorf("unescaped '$' or nested '${' inside ${%s:-...} default", varName)
			}
			def.WriteByte(raw[d])
			d++
		}
		if !closed {
			return nil, fmt.Errorf("unclosed '${' in lanes.env value")
		}
		parts = append(parts, laneEnvPart{
			varName:    varName,
			hasDefault: true,
			defVal:     def.String(),
		})
		i = d + 1
	}
	flushLit()
	return parts, nil
}

func sortedMapKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ResolveLaneEnv evaluates decls in sorted key order against lookup in a single pass
// (D-LEV4). When a ${VAR} reference without :-default is unset in lookup, the target
// entry is returned with SkippedUnset=true and MissingVar=VAR.
func ResolveLaneEnv(decls map[string]string, lookup func(string) (string, bool)) []ResolvedLaneEnv {
	if len(decls) == 0 {
		return nil
	}
	if lookup == nil {
		lookup = func(string) (string, bool) { return "", false }
	}
	out := make([]ResolvedLaneEnv, 0, len(decls))
	for _, key := range sortedMapKeys(decls) {
		parts, err := parseLaneEnvTemplate(decls[key])
		if err != nil {
			continue
		}
		var b strings.Builder
		skipped := false
		missing := ""
		for _, part := range parts {
			if part.varName == "" {
				b.WriteString(part.literal)
				continue
			}
			val, ok := lookup(part.varName)
			if !part.hasDefault {
				if !ok {
					skipped = true
					missing = part.varName
					break
				}
				b.WriteString(val)
				continue
			}
			if !ok || val == "" {
				b.WriteString(part.defVal)
				continue
			}
			b.WriteString(val)
		}
		if skipped {
			out = append(out, ResolvedLaneEnv{
				Name:         key,
				SkippedUnset: true,
				MissingVar:   missing,
			})
			continue
		}
		out = append(out, ResolvedLaneEnv{
			Name:  key,
			Value: b.String(),
		})
	}
	return out
}

// LookupEnv looks up key in an os.Environ()-style KEY=VALUE slice, honoring the last
// matching entry just like exec.Cmd.
func LookupEnv(env []string, key string) (string, bool) {
	prefix := key + "="
	val := ""
	found := false
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			val = entry[len(prefix):]
			found = true
		}
	}
	return val, found
}

// FormatLaneEnvBriefSection renders the deterministic summary block appended to
// {{FACTS}} when [lanes.env] is non-empty (D-LEV5).
func FormatLaneEnvBriefSection(resolved []ResolvedLaneEnv, durableDir string) string {
	if len(resolved) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("Repository lane environment (declared in `.tillr.toml` `[lanes.env]`):")
	for _, entry := range resolved {
		b.WriteByte('\n')
		if entry.SkippedUnset {
			fmt.Fprintf(&b, "- `%s`: not set in this run (`%s` was unset in the caller environment; declared in `.tillr.toml` `[lanes.env]`)", entry.Name, entry.MissingVar)
			continue
		}
		fmt.Fprintf(&b, "- `%s=%s` (exported from `.tillr.toml` `[lanes.env]`)", entry.Name, strconv.Quote(entry.Value))
	}
	fmt.Fprintf(&b, "\nNote: `YOLO_DURABLE_DIR` remains this run's isolated scratch directory (`%s`); any external path named above is outside the target worktree's tracked commit fence.", durableDir)
	return b.String()
}
