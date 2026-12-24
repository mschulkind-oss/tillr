package settings

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	pathpkg "path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Land is the optional [land] table (docs/design/fast-path-landing-and-batch-code-audit.md,
// "Strict repository declaration"). The zero value declares no regenerators.
type Land struct {
	// Regenerators run in declared order: a later one may read an earlier one's output.
	Regenerators []Regenerator
}

// Regenerator is one [[land.regenerators]] entry: a command that rewrites files derived
// from source. Command is an argv array and is never given to a shell.
type Regenerator struct {
	ID      string
	Command []string
	// DerivedPaths are the only paths Command may change: normalized, sorted, distinct
	// patterns that MatchScopePath accepts.
	DerivedPaths []string
	Timeout      time.Duration
}

// DerivedPaths returns every regenerator's normalized patterns, sorted.
func (l Land) DerivedPaths() []string {
	var out []string
	for _, r := range l.Regenerators {
		out = append(out, r.DerivedPaths...)
	}
	sort.Strings(out)
	return out
}

// Revision identifies the normalized [land] contract, so the planner and the lander can
// prove they loaded the same one. Spelling differences and other tables do not change it;
// regenerator order does.
func (l Land) Revision() string {
	// An array of tuples keeps every field boundary and the declared order unambiguous.
	entries := make([][4]any, len(l.Regenerators))
	for i, r := range l.Regenerators {
		entries[i] = [4]any{r.ID, r.Command, r.DerivedPaths, int64(r.Timeout)}
	}
	raw, _ := json.Marshal(entries) // strings and integers always marshal
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func parseLand(path string, values map[string]any) (Land, error) {
	var land Land
	for _, key := range keys(values) {
		if key != "regenerators" {
			return Land{}, fmt.Errorf("%s: land.%s: expected a known land key (regenerators)", path, key)
		}
		raw, ok := values[key].([]any)
		if !ok {
			return Land{}, fmt.Errorf("%s: land.regenerators: expected an array of tables ([[land.regenerators]])", path)
		}
		for i, item := range raw {
			full := fmt.Sprintf("land.regenerators[%d]", i)
			entry, ok := item.(map[string]any)
			if !ok {
				return Land{}, fmt.Errorf("%s: %s: expected a table", path, full)
			}
			regen, err := parseRegenerator(path, full, entry)
			if err != nil {
				return Land{}, err
			}
			for _, earlier := range land.Regenerators {
				if err := checkRegeneratorPair(path, full, earlier, regen); err != nil {
					return Land{}, err
				}
			}
			land.Regenerators = append(land.Regenerators, regen)
		}
	}
	return land, nil
}

// checkRegeneratorPair refuses a repeated ID, and patterns that could give one derived
// file two owners.
func checkRegeneratorPair(path, full string, earlier, later Regenerator) error {
	if earlier.ID == later.ID {
		return fmt.Errorf("%s: %s.id=%q: duplicate regenerator id", path, full, later.ID)
	}
	for _, a := range earlier.DerivedPaths {
		for _, b := range later.DerivedPaths {
			if ScopePatternsOverlap(a, b) {
				return fmt.Errorf("%s: %s.derived_paths: %q overlaps %q of regenerator %q; each derived path needs one regenerator", path, full, b, a, earlier.ID)
			}
		}
	}
	return nil
}

func parseRegenerator(path, full string, values map[string]any) (Regenerator, error) {
	refuse := func(key, expected string) error {
		return fmt.Errorf("%s: %s.%s: expected %s", path, full, key, expected)
	}
	for _, key := range keys(values) {
		switch key {
		case "id", "command", "derived_paths", "timeout":
		default:
			return Regenerator{}, refuse(key, "a known regenerator key (id, command, derived_paths or timeout)")
		}
	}
	var r Regenerator
	var ok bool
	if r.ID, ok = values["id"].(string); !ok || !ValidProfileName(r.ID) {
		return Regenerator{}, refuse("id", "a name matching [a-z0-9][a-z0-9_-]*")
	}

	argv, err := parseCIArgv(path, full+".command", values["command"], false)
	if err != nil {
		return Regenerator{}, err
	}
	if strings.ContainsAny(argv[0], " \t\r\n") || isShellWithDashC(argv) {
		return Regenerator{}, refuse("command", "an argv array with one argument per element, not a shell command string")
	}
	r.Command = argv

	if r.DerivedPaths, err = parseDerivedPaths(path, full+".derived_paths", values["derived_paths"]); err != nil {
		return Regenerator{}, err
	}

	str, ok := values["timeout"].(string)
	if !ok {
		return Regenerator{}, refuse("timeout", "a positive duration string")
	}
	if r.Timeout, err = time.ParseDuration(str); err != nil || r.Timeout <= 0 {
		return Regenerator{}, fmt.Errorf("%s: %s.timeout=%q: expected a positive duration", path, full, str)
	}
	return r, nil
}

func parseDerivedPaths(path, full string, value any) ([]string, error) {
	raw, ok := value.([]any)
	if !ok || len(raw) == 0 {
		return nil, fmt.Errorf("%s: %s: expected a nonempty array of repository-relative path patterns", path, full)
	}
	var out []string
	seen := make(map[string]bool, len(raw))
	for i, item := range raw {
		str, ok := item.(string)
		if !ok {
			return nil, fmt.Errorf("%s: %s[%d]: expected a string", path, full, i)
		}
		pattern, ok := normalizeDerivedPath(str)
		if !ok {
			return nil, fmt.Errorf("%s: %s[%d]=%q: expected a repository-relative path pattern below the repository root (no absolute paths, \"..\", .git or malformed globs)", path, full, i, str)
		}
		if link, external := externalSymlink(filepath.Dir(path), pattern); external {
			return nil, fmt.Errorf("%s: %s[%d]=%q: expected a path inside the repository, but %s is a symlink that leaves it or cannot be resolved", path, full, i, str, link)
		}
		if !seen[pattern] {
			seen[pattern] = true
			out = append(out, pattern)
		}
	}
	sort.Strings(out)
	return out, nil
}

// normalizeDerivedPath gives equivalent spellings one form: "./" and repeated slashes go
// away, and a directory's trailing "/" becomes "/**". It refuses a pattern made only of
// "*" and "**" segments, because that names the repository root.
func normalizeDerivedPath(raw string) (string, bool) {
	if raw == "" || strings.HasPrefix(raw, "/") || strings.Contains(raw, "\\") {
		return "", false
	}
	for _, seg := range strings.Split(raw, "/") {
		if seg == ".." { // refused before Clean, which would resolve it away
			return "", false
		}
	}
	pattern := pathpkg.Clean(raw)
	if strings.HasSuffix(raw, "/") && !strings.HasSuffix(pattern, "/**") {
		pattern += "/**"
	}
	if !ValidScopePattern(pattern) || strings.Trim(pattern, "*/") == "" {
		return "", false
	}
	return pattern, true
}

// externalSymlink walks the glob-free leading segments of pattern and reports the first
// symlink that resolves outside root or does not resolve. Segments after a glob can only
// be checked against a real tree, by whoever runs the command.
func externalSymlink(root, pattern string) (string, bool) {
	prefix := ""
	for _, seg := range strings.Split(pattern, "/") {
		if strings.ContainsAny(seg, "*?[") {
			return "", false
		}
		prefix = pathpkg.Join(prefix, seg)
		full := filepath.Join(root, filepath.FromSlash(prefix))
		info, err := os.Lstat(full)
		if err != nil {
			return "", false // not generated yet
		}
		if info.Mode()&os.ModeSymlink == 0 {
			continue
		}
		realRoot, rootErr := filepath.EvalSymlinks(root)
		target, err := filepath.EvalSymlinks(full)
		if rootErr != nil || err != nil {
			return prefix, true
		}
		// A relative root can resolve to a relative path beside an absolute target.
		realRoot, rootErr = filepath.Abs(realRoot)
		target, err = filepath.Abs(target)
		if rootErr != nil || err != nil {
			return prefix, true
		}
		if rel, err := filepath.Rel(realRoot, target); err != nil || !filepath.IsLocal(rel) {
			return prefix, true
		}
	}
	return "", false
}
