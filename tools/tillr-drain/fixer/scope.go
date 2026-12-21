package fixer

import (
	"crypto/sha256"
	"encoding/hex"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// GoTestSelector is a parsed go-test:<module>:<pkg>:<TestName> selector.
type GoTestSelector struct {
	Module   string
	Pkg      string
	TestName string
}

// ParseGoTestSelector parses a go-test:<module>:<pkg>:<TestName> selector.
func ParseGoTestSelector(id string) (GoTestSelector, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(id), goTestPrefix)
	if !ok {
		return GoTestSelector{}, false
	}
	parts := strings.SplitN(rest, ":", 3)
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return GoTestSelector{}, false
	}
	return GoTestSelector{
		Module:   parts[0],
		Pkg:      parts[1],
		TestName: parts[2],
	}, true
}

// TargetGoPackage returns the canonical <module>/<pkg> identifier for a parsed selector.
func TargetGoPackage(sel GoTestSelector) string {
	mod := strings.TrimSuffix(filepath.ToSlash(strings.TrimSpace(sel.Module)), "/")
	pkg := filepath.ToSlash(strings.TrimSpace(sel.Pkg))
	if pkg == "." || pkg == "" {
		return mod
	}
	if strings.HasPrefix(pkg, "./") {
		return path.Clean(mod + "/" + strings.TrimPrefix(pkg, "./"))
	}
	return mod + "/" + pkg
}

// GoTestParent returns the canonical package and top-level parent test name for a
// go-test:<module>:<pkg>:<TestName> selector, and whether TestName is a subtest.
func GoTestParent(id string) (pkg, parent string, isSubtest, ok bool) {
	sel, ok := ParseGoTestSelector(id)
	if !ok {
		return "", "", false, false
	}
	pkg = TargetGoPackage(sel)
	name := strings.TrimSpace(sel.TestName)
	if p, _, sub := strings.Cut(name, "/"); sub && p != "" {
		return pkg, p, true, true
	}
	return pkg, name, false, true
}

// FixerRecordedChecks extracts all check IDs and disabled-test selectors recorded
// in a fixer's trunk-green criterion text.
func FixerRecordedChecks(text string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, id := range FixerChecks(text) {
		add(id)
	}
	for _, line := range strings.Split(text, "\n") {
		if rest, ok := strings.CutPrefix(line, "Disabled test: "); ok {
			add(rest)
		}
	}
	return out
}

// FixerTargetPackages extracts all canonical target Go packages from a fixer's
// trunk-green criterion text (both `(red: ...)` and `Disabled test: ...` lines).
func FixerTargetPackages(text string) []string {
	seen := map[string]bool{}
	var out []string
	for _, id := range FixerRecordedChecks(text) {
		sel, ok := ParseGoTestSelector(id)
		if !ok {
			continue
		}
		pkg := TargetGoPackage(sel)
		if pkg != "" && !seen[pkg] {
			seen[pkg] = true
			out = append(out, pkg)
		}
	}
	sort.Strings(out)
	return out
}

// PathsOverlap reports whether any normalized repo-relative path in a overlaps any in b.
func PathsOverlap(a, b []string) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	norm := func(p string) string {
		p = filepath.ToSlash(strings.TrimSpace(p))
		p = strings.TrimSuffix(p, "/")
		if p == "" || p == "." || p == "/" || p == ".." {
			return ""
		}
		return p
	}
	for _, pa := range a {
		na := norm(pa)
		if na == "" {
			continue
		}
		for _, pb := range b {
			nb := norm(pb)
			if nb == "" {
				continue
			}
			if na == nb || strings.HasPrefix(na, nb+"/") || strings.HasPrefix(nb, na+"/") {
				return true
			}
		}
	}
	return false
}

var (
	goFileLineRe = regexp.MustCompile(`[^\s:]+\.go:\d+(?::\d+)?:`)
	hexAddrRe    = regexp.MustCompile(`0x[0-9a-fA-F]+`)
	durationRe   = regexp.MustCompile(`\(\d+(?:\.\d+)?s\)`)
	tmpDirRe     = regexp.MustCompile(`(?:/tmp|/var/folders|[^\s:]*\.yolo/durable)/[^\s:]+/`)
)

func isBenignGoLine(trimmed string) bool {
	if trimmed == "" {
		return true
	}
	switch {
	case isBarePassLine(trimmed):
		return true
	case strings.HasPrefix(trimmed, "=== RUN"),
		strings.HasPrefix(trimmed, "=== PAUSE"),
		strings.HasPrefix(trimmed, "=== CONT"),
		strings.HasPrefix(trimmed, "--- PASS:"),
		strings.HasPrefix(trimmed, "--- SKIP:"),
		strings.HasPrefix(trimmed, "ok  \t"),
		strings.HasPrefix(trimmed, "ok \t"),
		strings.HasPrefix(trimmed, "?   \t"):
		return true
	}
	return false
}

func isBarePassLine(trimmed string) bool {
	return len(trimmed) == 4 && strings.HasPrefix(trimmed, "PASS")
}

func isBareFailLine(trimmed string) bool {
	return len(trimmed) == 4 && strings.HasPrefix(trimmed, "FAIL")
}

func isConcreteFailureLine(trimmed string) bool {
	if isBenignGoLine(trimmed) {
		return false
	}
	lower := strings.ToLower(trimmed)
	switch {
	case strings.HasPrefix(trimmed, "--- FAIL:"),
		strings.HasPrefix(trimmed, "FAIL\t"),
		isBareFailLine(trimmed),
		strings.HasPrefix(trimmed, "panic:"),
		strings.HasPrefix(trimmed, "fatal error:"),
		goFileLineRe.MatchString(trimmed),
		strings.Contains(lower, "error:"),
		strings.Contains(lower, "fail:"),
		strings.Contains(lower, "failed"),
		strings.Contains(lower, "refused"),
		strings.Contains(lower, "exit status"),
		strings.Contains(lower, "timed out"),
		strings.Contains(lower, "deadlock"),
		strings.Contains(lower, "signal:"):
		return true
	}
	return false
}

// ExtractFailingLine extracts a concrete failing line from logText, detail, or firstLine.
// Returns ("", false) when the log and details carry no extractable failure.
func ExtractFailingLine(logText, detail, firstLine string) (string, bool) {
	if strings.TrimSpace(logText) != "" {
		var fallback string
		for _, raw := range strings.Split(logText, "\n") {
			trimmed := strings.TrimSpace(raw)
			if isBenignGoLine(trimmed) {
				continue
			}
			if isConcreteFailureLine(trimmed) {
				return trimmed, true
			}
			if fallback == "" && !strings.HasPrefix(trimmed, "# ") && !strings.HasPrefix(trimmed, "goroutine ") && !strings.HasPrefix(trimmed, "[") {
				fallback = trimmed
			}
		}
		if fallback != "" {
			return fallback, true
		}
	}
	for _, s := range []string{detail, firstLine} {
		for _, raw := range strings.Split(s, "\n") {
			trimmed := strings.TrimSpace(raw)
			if isBenignGoLine(trimmed) {
				continue
			}
			return trimmed, true
		}
	}
	return "", false
}

// NormalizeFailureLine removes volatile process and timing details from a concrete failure line.
func NormalizeFailureLine(line string) string {
	return normalizeSignatureLine(line)
}

func normalizeSignatureLine(line string) string {
	line = strings.TrimSpace(line)
	line = tmpDirRe.ReplaceAllString(line, "<tmp>/")
	line = hexAddrRe.ReplaceAllString(line, "0xADDR")
	line = durationRe.ReplaceAllString(line, "(DUR)")
	return strings.Join(strings.Fields(line), " ")
}

func isPerTestHeader(trimmed string) bool {
	return isBenignGoLine(trimmed) ||
		strings.HasPrefix(trimmed, "--- FAIL:") ||
		strings.HasPrefix(trimmed, "FAIL\t") ||
		isBareFailLine(trimmed) ||
		strings.HasPrefix(trimmed, "goroutine ") ||
		strings.HasPrefix(trimmed, "[signal ") ||
		strings.HasPrefix(trimmed, "# ")
}

// ExtractFailureSignature returns a normalized (package, first_failing_frame_or_assertion)
// signature for grouping same-package Go test failures, or "" when only a per-test header
// is present (which keeps the test in its own single-test scope).
func ExtractFailureSignature(pkg, logText, detail, firstLine string) string {
	if pkg == "" {
		return ""
	}
	scan := func(text string) string {
		var fallback string
		for _, raw := range strings.Split(text, "\n") {
			trimmed := strings.TrimSpace(raw)
			if isPerTestHeader(trimmed) {
				continue
			}
			if strings.HasPrefix(trimmed, "panic:") || strings.HasPrefix(trimmed, "fatal error:") || goFileLineRe.MatchString(trimmed) {
				return trimmed
			}
			if fallback == "" {
				fallback = trimmed
			}
		}
		return fallback
	}
	for _, src := range []string{logText, firstLine, detail} {
		if strings.TrimSpace(src) == "" {
			continue
		}
		if line := scan(src); line != "" {
			return pkg + "\x00" + normalizeSignatureLine(line)
		}
	}
	return ""
}

// FailureInput is one red check or disabled test selector to be scoped into a trunk fixer.
type FailureInput struct {
	CheckID   string
	LogText   string
	Detail    string
	FirstLine string
}

// FailureScope is one single-cause fixer scope produced by GroupFailureScopes.
type FailureScope struct {
	Key       string
	Package   string
	Signature string
	Checks    []string
}

// GroupFailureScopes partitions red checks and disabled test selectors into single-cause
// fixer scopes: never bundling different packages or different non-Go checks, and coalescing
// same-package Go tests when they share a parent test or an identical normalized failure signature.
func GroupFailureScopes(inputs []FailureInput) []FailureScope {
	type node struct {
		id        string
		isGo      bool
		pkg       string
		parent    string
		isSubtest bool
		sig       string
	}
	var nodes []node
	for _, in := range inputs {
		id := strings.TrimSpace(in.CheckID)
		if id == "" {
			continue
		}
		n := node{id: id}
		if pkg, parent, isSub, ok := GoTestParent(id); ok {
			n.isGo = true
			n.pkg = pkg
			n.parent = parent
			n.isSubtest = isSub
			n.sig = ExtractFailureSignature(pkg, in.LogText, in.Detail, in.FirstLine)
		}
		nodes = append(nodes, n)
	}
	if len(nodes) == 0 {
		return nil
	}

	parentIdx := make([]int, len(nodes))
	for i := range parentIdx {
		parentIdx[i] = i
	}
	var find func(int) int
	find = func(x int) int {
		for parentIdx[x] != x {
			parentIdx[x] = parentIdx[parentIdx[x]]
			x = parentIdx[x]
		}
		return x
	}
	union := func(a, b int) {
		ra, rb := find(a), find(b)
		if ra != rb {
			if ra < rb {
				parentIdx[rb] = ra
			} else {
				parentIdx[ra] = rb
			}
		}
	}

	byCheck := map[string]int{}
	byParent := map[string]int{}
	bySig := map[string]int{}
	for i, n := range nodes {
		if !n.isGo {
			if prev, ok := byCheck[n.id]; ok {
				union(prev, i)
			} else {
				byCheck[n.id] = i
			}
			continue
		}
		if n.sig != "" {
			if prev, ok := bySig[n.sig]; ok {
				union(prev, i)
			} else {
				bySig[n.sig] = i
			}
		}
		if n.parent != "" {
			pk := n.pkg + "\x00" + n.parent
			if prev, ok := byParent[pk]; ok {
				if n.isSubtest || nodes[prev].isSubtest || n.id == nodes[prev].id {
					union(prev, i)
				}
			} else {
				byParent[pk] = i
			}
		}
	}

	groups := map[int][]int{}
	var roots []int
	for i := range nodes {
		r := find(i)
		if _, ok := groups[r]; !ok {
			roots = append(roots, r)
		}
		groups[r] = append(groups[r], i)
	}

	byKey := map[string]*FailureScope{}
	var order []string
	for _, r := range roots {
		members := groups[r]
		first := nodes[members[0]]
		var key, pkg, sig string
		if !first.isGo {
			key = "check:" + first.id
		} else {
			pkg = first.pkg
			sigs := map[string]bool{}
			parents := map[string]bool{}
			anySub := false
			for _, idx := range members {
				m := nodes[idx]
				if m.sig != "" {
					sigs[m.sig] = true
				}
				if m.parent != "" {
					parents[m.parent] = true
				}
				anySub = anySub || m.isSubtest
			}
			if len(sigs) > 0 {
				sortedSigs := make([]string, 0, len(sigs))
				for s := range sigs {
					sortedSigs = append(sortedSigs, s)
				}
				sort.Strings(sortedSigs)
				sig = sortedSigs[0]
			}
			switch {
			case len(sigs) == 1 && len(parents) == 1 && !anySub:
				key = "go-sig:" + sig
			case len(parents) == 1 && anySub:
				for p := range parents {
					key = "go-parent:" + pkg + "\x00" + p
				}
			case sig != "":
				key = "go-sig:" + sig
			default:
				key = "go-test:" + first.id
			}
		}
		sc, exists := byKey[key]
		if !exists {
			sc = &FailureScope{Key: key, Package: pkg, Signature: sig}
			byKey[key] = sc
			order = append(order, key)
		}
		for _, idx := range members {
			if !slices.Contains(sc.Checks, nodes[idx].id) {
				sc.Checks = append(sc.Checks, nodes[idx].id)
			}
		}
	}
	sort.Strings(order)
	out := make([]FailureScope, 0, len(order))
	for _, key := range order {
		sc := byKey[key]
		sort.Strings(sc.Checks)
		out = append(out, *sc)
	}
	return out
}

// ScopedTrunkFixerID returns fixer-main-<sha12> for a single scope, or
// fixer-main-<sha12>-<scope6> when one proof yields multiple scopes.
func ScopedTrunkFixerID(redSHA, scopeKey string, totalScopes int) string {
	sha := strings.TrimSpace(redSHA)
	if len(sha) > 12 {
		sha = sha[:12]
	}
	base := TrunkFixerPrefix + strings.ToLower(sha)
	if totalScopes <= 1 || strings.TrimSpace(scopeKey) == "" {
		return base
	}
	sum := sha256.Sum256([]byte(scopeKey))
	return base + "-" + hex.EncodeToString(sum[:])[:6]
}
