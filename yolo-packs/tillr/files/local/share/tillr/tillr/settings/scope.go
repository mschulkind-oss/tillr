package settings

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// Scope is the drain-level repository ownership allow-list.
type Scope struct {
	Owns    []string
	OwnsSet bool
}

// ToolProfile overrides top-level sync and scope fields.
type ToolProfile struct {
	Roadmaps      []string
	RoadmapsSet   bool
	DesignDirs    []string
	DesignDirsSet bool
	Owns          []string
	OwnsSet       bool
}

var toolNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// ValidScopePattern validates a repository-relative POSIX scope glob.
func ValidScopePattern(pattern string) bool {
	if pattern == "" || strings.Contains(pattern, "\\") || strings.HasPrefix(pattern, "/") || strings.HasPrefix(pattern, "./") {
		return false
	}
	trimmed := strings.TrimSuffix(pattern, "/")
	if trimmed == "" {
		return false
	}
	for i, seg := range strings.Split(trimmed, "/") {
		if seg == "" || seg == "." || seg == ".." || (i == 0 && seg == ".git") {
			return false
		}
		if strings.Contains(seg, "**") && seg != "**" {
			return false
		}
		if _, err := path.Match(seg, ""); err != nil {
			return false
		}
	}
	return true
}

// MatchScopePath reports whether relPath is covered by pattern.
func MatchScopePath(pattern, relPath string) bool {
	if !ValidScopePattern(pattern) || relPath == "" || strings.HasPrefix(relPath, "/") || strings.HasSuffix(relPath, "/") || strings.Contains(relPath, "\\") {
		return false
	}
	pathSegs := strings.Split(relPath, "/")
	for i, seg := range pathSegs {
		if seg == "" || seg == "." || seg == ".." || (i == 0 && seg == ".git") {
			return false
		}
	}
	return matchScopeSegments(scopeSegments(pattern), pathSegs)
}

func matchScopeSegments(pat, parts []string) bool {
	if len(pat) == 0 {
		return len(parts) == 0
	}
	if pat[0] == "**" {
		for i := 0; i <= len(parts); i++ {
			if matchScopeSegments(pat[1:], parts[i:]) {
				return true
			}
		}
		return false
	}
	if len(parts) == 0 {
		return false
	}
	ok, err := path.Match(pat[0], parts[0])
	return err == nil && ok && matchScopeSegments(pat[1:], parts[1:])
}

func MatchScopePaths(patterns []string, relPath string) bool {
	for _, pattern := range patterns {
		if MatchScopePath(pattern, relPath) {
			return true
		}
	}
	return false
}

// MatchAnyScopePath is the shared name used by scope consumers.
func MatchAnyScopePath(patterns []string, relPath string) bool {
	return MatchScopePaths(patterns, relPath)
}

// ScopePatternsOverlap reports whether two patterns can match a common path.
func ScopePatternsOverlap(a, b string) bool {
	if !ValidScopePattern(a) || !ValidScopePattern(b) {
		return false
	}
	pa := scopeSegments(a)
	pb := scopeSegments(b)
	return scopeIntersection(pa, pb)
}

func scopeSegments(pattern string) []string {
	if strings.HasSuffix(pattern, "/") {
		return append(strings.Split(strings.TrimSuffix(pattern, "/"), "/"), "*", "**")
	}
	return strings.Split(pattern, "/")
}

func scopeIntersection(a, b []string) bool {
	type state struct{ i, j int }
	seen := map[state]bool{}
	queue := []state{{0, 0}}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		if seen[n] {
			continue
		}
		seen[n] = true
		if n.i == len(a) && n.j == len(b) {
			return true
		}
		if n.i < len(a) && a[n.i] == "**" {
			queue = append(queue, state{n.i + 1, n.j})
			if n.j < len(b) {
				queue = append(queue, state{n.i, n.j + 1})
			}
		}
		if n.j < len(b) && b[n.j] == "**" {
			queue = append(queue, state{n.i, n.j + 1})
			if n.i < len(a) {
				queue = append(queue, state{n.i + 1, n.j})
			}
		}
		if n.i < len(a) && n.j < len(b) && a[n.i] != "**" && b[n.j] != "**" && scopeSegmentPair(a[n.i], b[n.j]) {
			queue = append(queue, state{n.i + 1, n.j + 1})
		}
	}
	return false
}

type scopeToken struct {
	pattern string
	kind    byte
}

func parseScopeTokens(pattern string) []scopeToken {
	runes := []rune(pattern)
	var tokens []scopeToken
	for i := 0; i < len(runes); {
		switch runes[i] {
		case '*':
			tokens = append(tokens, scopeToken{kind: '*'})
			i++
		case '?':
			tokens = append(tokens, scopeToken{kind: '?'})
			i++
		case '[':
			j := i + 1
			if j < len(runes) && runes[j] == '^' {
				j++
			}
			if j < len(runes) && runes[j] == ']' {
				j++
			}
			for j < len(runes) && runes[j] != ']' {
				j++
			}
			j++
			tokens = append(tokens, scopeToken{pattern: string(runes[i:j]), kind: '['})
			i = j
		default:
			tokens = append(tokens, scopeToken{pattern: string(runes[i]), kind: 'l'})
			i++
		}
	}
	return tokens
}

type scopeRuneRange struct{ lo, hi rune }

func scopeClass(token scopeToken) ([]scopeRuneRange, bool) {
	runes := []rune(token.pattern)
	i, negated := 1, false
	if runes[i] == '^' {
		negated, i = true, i+1
	}
	var ranges []scopeRuneRange
	for i < len(runes)-1 {
		lo, hi := runes[i], runes[i]
		i++
		if i < len(runes)-1 && runes[i] == '-' {
			hi = runes[i+1]
			i += 2
		}
		ranges = append(ranges, scopeRuneRange{lo, hi})
	}
	return ranges, negated
}

func scopeTokenIntersects(a, b scopeToken) bool {
	if a.kind == '*' || a.kind == '?' || b.kind == '*' || b.kind == '?' {
		return true
	}
	if a.kind == 'l' && b.kind == 'l' {
		return a.pattern == b.pattern
	}
	if a.kind == 'l' || b.kind == 'l' {
		literal, class := a, b
		if b.kind == 'l' {
			literal, class = b, a
		}
		r := []rune(literal.pattern)[0]
		if class.kind != '[' {
			return false
		}
		ranges, negated := scopeClass(class)
		found := false
		for _, interval := range ranges {
			found = found || interval.lo <= r && r <= interval.hi
		}
		return found != negated && r != '/'
	}
	ra, na := scopeClass(a)
	rb, nb := scopeClass(b)
	if na && nb {
		return true
	}
	if na {
		ra, rb = rb, ra
		na, nb = nb, na
	}
	if !nb {
		for _, x := range ra {
			for _, y := range rb {
				lo, hi := x.lo, x.hi
				if y.lo > lo {
					lo = y.lo
				}
				if y.hi < hi {
					hi = y.hi
				}
				if lo <= hi && (lo != '/' || lo < hi) {
					return true
				}
			}
		}
		return false
	}
	for _, x := range ra {
		candidates := []rune{x.lo, x.hi}
		for _, excluded := range rb {
			candidates = append(candidates, excluded.lo-1, excluded.hi+1)
		}
		for _, r := range candidates {
			if r < x.lo || r > x.hi || r == '/' {
				continue
			}
			excluded := false
			for _, interval := range rb {
				if interval.lo <= r && r <= interval.hi {
					excluded = true
					break
				}
			}
			if !excluded {
				return true
			}
		}
	}
	return false
}

func scopeSegmentPair(a, b string) bool {
	ta, tb := parseScopeTokens(a), parseScopeTokens(b)
	type state struct{ i, j int }
	seen := map[state]bool{}
	queue := []state{{}}
	for len(queue) > 0 {
		s := queue[0]
		queue = queue[1:]
		if seen[s] {
			continue
		}
		seen[s] = true
		if s.i == len(ta) && s.j == len(tb) {
			return true
		}
		if s.i < len(ta) && ta[s.i].kind == '*' {
			queue = append(queue, state{s.i + 1, s.j})
		}
		if s.j < len(tb) && tb[s.j].kind == '*' {
			queue = append(queue, state{s.i, s.j + 1})
		}
		if s.i == len(ta) || s.j == len(tb) || !scopeTokenIntersects(ta[s.i], tb[s.j]) {
			continue
		}
		i, j := s.i+1, s.j+1
		if ta[s.i].kind == '*' {
			i = s.i
		}
		if tb[s.j].kind == '*' {
			j = s.j
		}
		queue = append(queue, state{i, j})
	}
	return false
}

func ScopeSetsOverlap(a, b []string) (string, string, bool) {
	for _, ap := range a {
		for _, bp := range b {
			if ScopePatternsOverlap(ap, bp) {
				return ap, bp, true
			}
		}
	}
	return "", "", false
}

func parseScopeTable(pathName string, values map[string]any) (Scope, error) {
	cfg := Scope{}
	for _, key := range keys(values) {
		if key != "owns" {
			return Scope{}, fmt.Errorf("%s: unknown scope key %q (expected owns)", pathName, key)
		}
		patterns, ok := values[key].([]any)
		if !ok {
			return Scope{}, fmt.Errorf("%s: scope.owns: expected an array of strings", pathName)
		}
		owns := make([]string, 0, len(patterns))
		for i, raw := range patterns {
			pattern, ok := raw.(string)
			if !ok || !ValidScopePattern(pattern) {
				return Scope{}, fmt.Errorf("%s: scope.owns[%d]: expected a clean repository-relative POSIX glob", pathName, i)
			}
			owns = append(owns, pattern)
		}
		cfg.Owns = owns
		cfg.OwnsSet = true
	}
	return cfg, nil
}

func parseStringArray(pathName, full string, value any) ([]string, bool) {
	list, ok := value.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		str, ok := item.(string)
		if !ok {
			return nil, false
		}
		out = append(out, str)
	}
	return out, true
}

func parseToolProfiles(pathName string, values map[string]any) (map[string]ToolProfile, error) {
	profiles := make(map[string]ToolProfile)
	for _, name := range keys(values) {
		if !toolNameRE.MatchString(name) {
			return nil, fmt.Errorf("%s: invalid tools profile name %q", pathName, name)
		}
		stanza, ok := values[name].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s: tools.%s: expected a table", pathName, name)
		}
		profile := ToolProfile{}
		for _, key := range keys(stanza) {
			value := stanza[key]
			switch key {
			case "roadmaps":
				items, ok := parseStringArray(pathName, "tools."+name+".roadmaps", value)
				if !ok {
					return nil, fmt.Errorf("%s: tools.%s.roadmaps: expected an array of strings", pathName, name)
				}
				profile.Roadmaps, profile.RoadmapsSet = items, true
			case "design_dirs":
				items, ok := parseStringArray(pathName, "tools."+name+".design_dirs", value)
				if !ok {
					return nil, fmt.Errorf("%s: tools.%s.design_dirs: expected an array of strings", pathName, name)
				}
				normalized := make([]string, 0, len(items))
				for _, item := range items {
					if d := normalizeDesignDir(item); d != "" {
						normalized = append(normalized, d)
					}
				}
				profile.DesignDirs, profile.DesignDirsSet = normalized, true
			case "owns":
				items, ok := parseStringArray(pathName, "tools."+name+".owns", value)
				if !ok {
					return nil, fmt.Errorf("%s: tools.%s.owns: expected an array of strings", pathName, name)
				}
				for i, pattern := range items {
					if !ValidScopePattern(pattern) {
						return nil, fmt.Errorf("%s: tools.%s.owns[%d]: expected a clean repository-relative POSIX glob", pathName, name, i)
					}
				}
				profile.Owns, profile.OwnsSet = items, true
			default:
				return nil, fmt.Errorf("%s: unknown tools.%s key %q (expected roadmaps, design_dirs or owns)", pathName, name, key)
			}
		}
		profiles[name] = profile
	}
	return profiles, nil
}

// ReadWithOverlay reads tracked settings and overlays sync, scope and tickets
// (bridges and routes, appended after the tracked entries) from the untracked
// .tillr/local.toml file.
func ReadWithOverlay(root string) (Settings, error) {
	s, err := Read(root)
	if err != nil {
		return Settings{}, err
	}
	return overlayLocal(root, s)
}

func overlayLocal(root string, s Settings) (Settings, error) {
	pathName := filepath.Join(root, ".tillr", "local.toml")
	raw, err := os.ReadFile(pathName)
	if os.IsNotExist(err) {
		return s, nil
	}
	if err != nil {
		return Settings{}, fmt.Errorf("%s: expected a readable settings file: %w", pathName, err)
	}
	var tables map[string]any
	if err := toml.Unmarshal(raw, &tables); err != nil {
		return Settings{}, fmt.Errorf("%s: expected valid TOML: %w", pathName, err)
	}
	for _, table := range keys(tables) {
		values, ok := tables[table].(map[string]any)
		if !ok {
			return Settings{}, fmt.Errorf("%s: %s: expected a table", pathName, table)
		}
		if table != "sync" && table != "scope" && table != "tickets" && table != "origin" {
			return Settings{}, fmt.Errorf("%s: table %s is not allowed in the local overlay (only sync, scope, tickets or origin)", pathName, table)
		}
		if table == "origin" {
			local, err := parseOrigin(pathName, values)
			if err != nil {
				return Settings{}, err
			}
			trackedPath := filepath.Join(root, ".tillr.toml")
			if err := validateOriginWatchers(trackedPath, pathName, s.Origin.Watchers, local.Watchers); err != nil {
				return Settings{}, err
			}
			s.Origin.Watchers = append(s.Origin.Watchers, local.Watchers...)
		}
		if table == "tickets" {
			local, err := parseTickets(pathName, values)
			if err != nil {
				return Settings{}, err
			}
			trackedPath := filepath.Join(root, ".tillr.toml")
			for _, b := range local.Bridges {
				for _, tracked := range s.Tickets.Bridges {
					if tracked.Name == b.Name {
						return Settings{}, fmt.Errorf("%s: tickets.bridge %q is also declared in %s; a bridge name must be unique across both files", pathName, b.Name, trackedPath)
					}
				}
			}
			s.Tickets.Bridges = append(s.Tickets.Bridges, local.Bridges...)
			s.Tickets.Routes = append(s.Tickets.Routes, local.Routes...)
			if err := validateTicketRoutes(pathName, s.Tickets.Routes); err != nil {
				return Settings{}, err
			}
			if err := validateTicketPolicy(pathName, s.Tickets); err != nil {
				return Settings{}, err
			}
		}
		if table == "scope" {
			cfg, err := parseScopeTable(pathName, values)
			if err != nil {
				return Settings{}, err
			}
			if cfg.OwnsSet {
				s.Scope = cfg
			}
		}
		if table == "sync" {
			for _, key := range keys(values) {
				if key != "roadmaps" && key != "design_dirs" {
					return Settings{}, fmt.Errorf("%s: unknown sync key %q in local overlay", pathName, key)
				}
				items, ok := parseStringArray(pathName, "sync."+key, values[key])
				if !ok {
					return Settings{}, fmt.Errorf("%s: sync.%s: expected an array of strings", pathName, key)
				}
				if key == "roadmaps" {
					s.Sync.Roadmaps, s.Sync.RoadmapsSet = items, true
				}
				if key == "design_dirs" {
					normalized := make([]string, 0, len(items))
					for _, item := range items {
						if d := normalizeDesignDir(item); d != "" {
							normalized = append(normalized, d)
						}
					}
					s.Sync.DesignDirs, s.Sync.DesignDirsSet = normalized, true
				}
			}
		}
	}
	return s, nil
}

// ResolveTool applies the selected tool profile and local overlay.
func (s Settings) ResolveTool(name string) (Settings, error) {
	base := s
	if name == "" {
		if s.root != "" {
			return overlayLocal(s.root, base)
		}
		return base, nil
	}
	profile, ok := base.Tools[name]
	if !ok {
		names := make([]string, 0, len(base.Tools))
		for tool := range base.Tools {
			names = append(names, tool)
		}
		sort.Strings(names)
		return Settings{}, fmt.Errorf("unknown tool %q (declared tools: %s)", name, strings.Join(names, ", "))
	}
	if profile.RoadmapsSet {
		base.Sync.Roadmaps, base.Sync.RoadmapsSet = append([]string(nil), profile.Roadmaps...), true
	}
	if profile.DesignDirsSet {
		base.Sync.DesignDirs, base.Sync.DesignDirsSet = append([]string(nil), profile.DesignDirs...), true
	}
	if profile.OwnsSet {
		base.Scope.Owns, base.Scope.OwnsSet = append([]string(nil), profile.Owns...), true
	}
	if s.root != "" {
		return overlayLocal(s.root, base)
	}
	return base, nil
}
