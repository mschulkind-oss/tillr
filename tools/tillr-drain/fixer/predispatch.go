package fixer

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr/disabledtests"
	"github.com/mschulkind-oss/tillr/settings"
)

const disabledSelectorLabel = "Disabled test: "

// TipCheckPayload is the structured pre-dispatch tip-verification summary
// recorded in drain.fixer-logs and projected into {{FACTS}}.
type TipCheckPayload struct {
	CheckedTip          string   `json:"checked_tip,omitempty"`
	LastConfirmedRedTip string   `json:"last_confirmed_red_tip,omitempty"`
	Passed              []string `json:"passed,omitempty"`
	Failed              []string `json:"failed,omitempty"`
	Absent              []string `json:"absent,omitempty"`
	DisabledPassed      []string `json:"disabled_passed,omitempty"`
	DisabledAbsent      []string `json:"disabled_absent,omitempty"`
	TouchingCommits     []string `json:"touching_commits,omitempty"`
	CompileError        string   `json:"compile_error,omitempty"`
}

// FixerNamedChecksAndSelectors extracts all unique check IDs and selectors from a
// fixer's trunk-green criterion text, including both `(red: ...)` and
// `Disabled test: <selector>` lines.
func FixerNamedChecksAndSelectors(text string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		out = append(out, id)
	}
	for _, id := range FixerChecks(text) {
		add(id)
	}
	for _, line := range strings.Split(text, "\n") {
		if rest, ok := strings.CutPrefix(line, disabledSelectorLabel); ok {
			add(rest)
		}
	}
	return out
}

// IsWholeModuleGoSuite reports whether id names a whole-module go-test-* suite
// check (as opposed to a leaf go-test:<module>:<pkg>:<TestName> selector).
func IsWholeModuleGoSuite(id string) bool {
	return strings.HasPrefix(strings.TrimSpace(id), "go-test-")
}

// IsNamedGoTestSelector reports whether id is a valid go-test:<module>:<pkg>:<TestName> selector.
func IsNamedGoTestSelector(id string) bool {
	_, ok := ParseGoTestSelector(id)
	return ok
}

// NarrowFixerCriteriaRed updates the `(red: ...)` list in a fixer's trunk-green
// criterion text to remaining. If `(red: ...)` is absent, text is returned unchanged.
func NarrowFixerCriteriaRed(text string, remaining []string) string {
	start := strings.Index(text, "(red: ")
	if start < 0 {
		return text
	}
	endRel := strings.Index(text[start:], ")")
	if endRel < 0 {
		return text
	}
	end := start + endRel + 1
	if len(remaining) == 0 {
		return text[:start] + "(red: none)" + text[end:]
	}
	return text[:start] + "(red: " + strings.Join(remaining, ", ") + ")" + text[end:]
}

var (
	shaInTextRe   = regexp.MustCompile(`(?:the full gate is green at|trunk proof of)\s+([0-9a-fA-F]{7,40})`)
	goCompileRe   = regexp.MustCompile(`(?m)^(?:#\s+\S+|FAIL\s+\S+\s+\[build failed\]|.*\[build failed\]|.*\[setup failed\])`)
	goFileErrorRe = regexp.MustCompile(`(?m)^[^\s:]+\.go:\d+(?::\d+)?:`)
)

// ExtractShortSHAFromFixer extracts the filing commit SHA prefix from a fixer item
// ID or its trunk-green criterion text.
func ExtractShortSHAFromFixer(itemID, criteriaText string) string {
	for _, prefix := range []string{TrunkFixerPrefix, "repair-disabled-"} {
		if rest, ok := strings.CutPrefix(itemID, prefix); ok {
			sha := strings.SplitN(rest, "-", 2)[0]
			if len(sha) >= 7 && isHex(sha) {
				return sha
			}
		}
	}
	if m := shaInTextRe.FindStringSubmatch(criteriaText); len(m) == 2 {
		return m[1]
	}
	return ""
}

func isHex(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// IsGoCompileError reports whether a replay error or output represents a Go
// compilation/build failure rather than an infrastructure/machinery error or stall.
func IsGoCompileError(detail string, err error) bool {
	combined := detail
	if err != nil {
		if combined != "" {
			combined += "\n"
		}
		combined += err.Error()
	}
	if combined == "" {
		return false
	}
	lower := strings.ToLower(combined)
	for _, infra := range []string{
		"context deadline exceeded",
		"context canceled",
		"watchdog",
		"stalled",
		"worktree add",
		"no such file or directory",
	} {
		if strings.Contains(lower, infra) && !strings.Contains(lower, "[build failed]") {
			return false
		}
	}
	if goCompileRe.MatchString(combined) {
		return true
	}
	if goFileErrorRe.MatchString(combined) && strings.Contains(lower, "build failed") {
		return true
	}
	return false
}

// ReadCheckReadsInDir reads the declared `reads` slice for checkID from the
// check declarations directory in dir. Returns (["."], true) when declared with
// empty reads, or (nil, false) when not found.
func ReadCheckReadsInDir(dir, checkID string) ([]string, bool) {
	if dir == "" || checkID == "" {
		return nil, false
	}
	checksDir, err := settings.ReadChecksDir(dir)
	if err != nil {
		return nil, false
	}
	base := filepath.Join(dir, filepath.FromSlash(checksDir))
	parse := func(path string) ([]string, bool) {
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, false
		}
		var decl struct {
			ID    string   `json:"id"`
			Reads []string `json:"reads"`
		}
		if json.Unmarshal(raw, &decl) != nil || decl.ID != checkID {
			return nil, false
		}
		if len(decl.Reads) == 0 {
			return []string{"."}, true
		}
		return decl.Reads, true
	}
	if filepath.Base(checkID) == checkID {
		if reads, ok := parse(filepath.Join(base, checkID+".json")); ok {
			return reads, true
		}
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		return nil, false
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		if reads, ok := parse(filepath.Join(base, e.Name())); ok {
			return reads, true
		}
	}
	return nil, false
}

// ReadCheckReadsAtCommit reads the declared `reads` slice for checkID at commit
// rev using git show, falling back to ReadCheckReadsInDir on root if needed.
func ReadCheckReadsAtCommit(ctx context.Context, root, rev, checkID string) ([]string, bool) {
	if root == "" || checkID == "" {
		return nil, false
	}
	if rev != "" && filepath.Base(checkID) == checkID {
		checksDir := settings.DefaultChecksDir
		if cfgOut, err := RawGit(ctx, root, nil, "show", rev+":.tillr.toml"); err == nil {
			// If .tillr.toml exists, parse via temp or ReadChecksDir on root.
			_ = cfgOut
		}
		if cfg, err := settings.Read(root); err == nil {
			checksDir = cfg.ChecksDir()
		}
		specPath := filepath.ToSlash(filepath.Join(filepath.FromSlash(checksDir), checkID+".json"))
		if raw, err := RawGit(ctx, root, nil, "show", rev+":"+specPath); err == nil {
			var decl struct {
				ID    string   `json:"id"`
				Reads []string `json:"reads"`
			}
			if json.Unmarshal([]byte(raw), &decl) == nil && decl.ID == checkID {
				if len(decl.Reads) == 0 {
					return []string{"."}, true
				}
				return decl.Reads, true
			}
		}
	}
	return ReadCheckReadsInDir(root, checkID)
}

// DisabledSelectorsAtDir returns the set of selectors listed in the tracked
// disabled-tests file inside dir.
func DisabledSelectorsAtDir(dir string) (map[string]bool, error) {
	if dir == "" {
		return map[string]bool{}, nil
	}
	cfg, err := settings.Read(dir)
	if err != nil {
		return nil, err
	}
	listPath := filepath.Join(dir, filepath.FromSlash(cfg.DisabledTestsPath()))
	list, err := disabledtests.Load(listPath)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]bool{}, nil
		}
		return nil, err
	}
	out := make(map[string]bool, len(list.Disabled))
	for _, entry := range list.Disabled {
		if entry.Selector != "" {
			out[entry.Selector] = true
		}
	}
	return out, nil
}

// TouchingCommitsInRange lists first-parent commits in fromSHA..toSHA that touched
// the packages/paths corresponding to selectors, formatted as "<short> <subject>".
func TouchingCommitsInRange(ctx context.Context, root, fromSHA, toSHA string, selectors []string) []string {
	if root == "" || fromSHA == "" || toSHA == "" || fromSHA == toSHA {
		return nil
	}
	seenPaths := map[string]bool{}
	var paths []string
	for _, sel := range selectors {
		if parsed, ok := ParseGoTestSelector(sel); ok {
			p := repoRelPackageDir(root, parsed)
			if p != "" && !seenPaths[p] {
				seenPaths[p] = true
				paths = append(paths, p)
			}
		}
	}
	args := []string{"log", "--first-parent", "-n", "20", "--format=%h %s", fromSHA + ".." + toSHA}
	if len(paths) > 0 {
		sort.Strings(paths)
		args = append(args, "--")
		args = append(args, paths...)
	}
	out, err := RawGit(ctx, root, nil, args...)
	if err != nil {
		return nil
	}
	var commits []string
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			commits = append(commits, line)
		}
	}
	return commits
}

func repoRelPackageDir(root string, sel GoTestSelector) string {
	mod := strings.TrimSuffix(filepath.ToSlash(strings.TrimSpace(sel.Module)), "/")
	pkg := filepath.ToSlash(strings.TrimSpace(sel.Pkg))
	if mod == "" {
		return ""
	}
	if pkg == "." || pkg == "" {
		return mod
	}
	if raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(mod), "go.mod")); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if fields := strings.Fields(line); len(fields) >= 2 && fields[0] == "module" {
				modPath := strings.Trim(fields[1], `"`)
				if pkg == modPath {
					return mod
				}
				if suffix, ok := strings.CutPrefix(pkg, modPath+"/"); ok && suffix != "" {
					return mod + "/" + suffix
				}
				break
			}
		}
	}
	if strings.HasPrefix(pkg, "./") {
		return mod + "/" + strings.TrimPrefix(pkg, "./")
	}
	return mod
}

// NonGoReadsDisjoint reports whether changedPaths between last_confirmed_red_tip
// and current_tip are disjoint from checkID's declared reads.
func NonGoReadsDisjoint(ctx context.Context, root, fromSHA, toSHA, checkID string) (bool, error) {
	if root == "" || fromSHA == "" || toSHA == "" || fromSHA == toSHA {
		return false, nil
	}
	reads, ok := ReadCheckReadsAtCommit(ctx, root, toSHA, checkID)
	if !ok {
		return false, nil
	}
	out, err := RawGit(ctx, root, nil, "diff", "--name-only", fromSHA+".."+toSHA)
	if err != nil {
		return false, err
	}
	var changed []string
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if p := filepath.ToSlash(strings.TrimSpace(line)); p != "" {
			changed = append(changed, p)
		}
	}
	if len(changed) == 0 {
		return true, nil
	}
	overlap, _ := heavy.ScopesOverlap(changed, reads)
	return !overlap, nil
}

// FormatTipCheckSummary formats a TipCheckPayload into a concise brief section
// for {{FACTS}}.
func FormatTipCheckSummary(p TipCheckPayload) string {
	if p.CheckedTip == "" {
		return ""
	}
	shortTip := p.CheckedTip
	if len(shortTip) > 12 {
		shortTip = shortTip[:12]
	}
	var lines []string
	if len(p.DisabledPassed) > 0 {
		lines = append(lines, fmt.Sprintf("Pre-dispatch tip check at %s: %s PASSED at tip, but remain listed in tools/gate/disabled-tests.json (do not leave permanently disabled: verify the root cause is fixed and remove the disabled entry).", shortTip, strings.Join(p.DisabledPassed, ", ")))
		if len(p.TouchingCommits) > 0 {
			lines = append(lines, "Commits touching this package since last confirmed red tip:")
			for _, c := range p.TouchingCommits {
				lines = append(lines, "- "+c)
			}
		}
	}
	if len(p.DisabledAbsent) > 0 {
		lines = append(lines, fmt.Sprintf("Pre-dispatch tip check at %s: %s are ABSENT (deleted or renamed) at tip while still listed in tools/gate/disabled-tests.json; remove the stale entry and verify coverage was not silently lost.", shortTip, strings.Join(p.DisabledAbsent, ", ")))
	}
	if len(p.Passed) > 0 {
		lines = append(lines, fmt.Sprintf("Pre-dispatch tip check at %s: already passed on tip (resolved): %s", shortTip, strings.Join(p.Passed, ", ")))
	}
	if len(p.Absent) > 0 {
		lines = append(lines, fmt.Sprintf("Pre-dispatch tip check at %s: absent on tip: %s", shortTip, strings.Join(p.Absent, ", ")))
	}
	if len(p.Failed) > 0 {
		lines = append(lines, fmt.Sprintf("Pre-dispatch tip check at %s: confirmed failing on tip: %s", shortTip, strings.Join(p.Failed, ", ")))
	}
	if strings.TrimSpace(p.CompileError) != "" {
		lines = append(lines, fmt.Sprintf("Pre-dispatch tip check at %s failed to compile:\n%s", shortTip, strings.TrimSpace(p.CompileError)))
	}
	return strings.Join(lines, "\n")
}

// SliceDiff removes any element in drop from items, preserving order.
func SliceDiff(items, drop []string) []string {
	if len(drop) == 0 {
		return append([]string(nil), items...)
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		if !slices.Contains(drop, it) {
			out = append(out, it)
		}
	}
	return out
}
