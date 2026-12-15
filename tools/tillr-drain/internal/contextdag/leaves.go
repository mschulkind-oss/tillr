package contextdag

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// Deterministic leaf node IDs built into contextdag with zero repo-local config.
const (
	LeafBuildContract   = "repo:build-contract"
	LeafTreeAndPackages = "repo:tree-and-packages"
	LeafDocsIndex       = "docs:index"
	LeafRulingsRoadmap  = "docs:rulings-roadmap"
	LeafIntakeRules     = "seat:intake-rules"
	LeafOpenDefects     = "ops:open-defects"
)

const (
	defaultMaxTreeEntries   = 120
	defaultMaxSymbolsPerPkg = 25
	defaultMaxTestsPerPkg   = 25
	defaultMaxOpenItems     = 25
	defaultMaxActiveAlarms  = 25
	defaultTreeMaxDepth     = 3
)

// LeafOptions configures deterministic context leaf generation.
type LeafOptions struct {
	RepoRoot        string
	BaseSHA         string
	StorePath       string // optional; defaults to <RepoRoot>/.tillr/state.db
	MaxOpenItems    int    // optional; defaults to 25
	MaxActiveAlarms int    // optional; defaults to 25
}

// DeterministicLeafIDs returns the ordered list of built-in deterministic leaf node IDs.
func DeterministicLeafIDs() []string {
	return []string{
		LeafBuildContract,
		LeafTreeAndPackages,
		LeafDocsIndex,
		LeafRulingsRoadmap,
		LeafIntakeRules,
		LeafOpenDefects,
	}
}

// BuildDeterministicLeaf builds the named deterministic leaf snapshot without invoking an LLM
// or requiring any repo-local config file.
func BuildDeterministicLeaf(ctx context.Context, nodeID string, opts LeafOptions) (Snapshot, error) {
	if strings.TrimSpace(opts.RepoRoot) == "" {
		return Snapshot{}, errors.New("contextdag: repo_root is required")
	}
	switch nodeID {
	case LeafBuildContract:
		return BuildRepoBuildContract(ctx, opts.RepoRoot, opts.BaseSHA)
	case LeafTreeAndPackages:
		return BuildRepoTreeAndPackages(ctx, opts.RepoRoot, opts.BaseSHA)
	case LeafDocsIndex:
		return BuildDocsIndex(ctx, opts.RepoRoot, opts.BaseSHA)
	case LeafRulingsRoadmap:
		return BuildDocsRulingsRoadmap(ctx, opts.RepoRoot, opts.BaseSHA)
	case LeafIntakeRules:
		return BuildSeatIntakeRules(ctx, opts.RepoRoot, opts.BaseSHA)
	case LeafOpenDefects:
		return BuildOpsOpenDefects(ctx, opts)
	default:
		return Snapshot{}, fmt.Errorf("contextdag: unknown deterministic leaf %q", nodeID)
	}
}

func makeLeafSnapshot(nodeID, baseSHA string, watchPaths []string, body string) Snapshot {
	return Snapshot{
		NodeID:        nodeID,
		BaseSHA:       baseSHA,
		WatchPaths:    watchPaths,
		CreatedAt:     time.Now().UTC(),
		ContentSHA256: sha256Hex([]byte(body)),
		Body:          body,
	}
}

// BuildRepoBuildContract builds the `repo:build-contract` leaf: taskfile detection and recipes,
// `git config user.name`/`user.email` status, and gate policy/checks summary.
func BuildRepoBuildContract(ctx context.Context, repoRoot, baseSHA string) (Snapshot, error) {
	if strings.TrimSpace(repoRoot) == "" {
		return Snapshot{}, errors.New("contextdag: repo_root is required")
	}
	watchPaths := []string{
		".justfile",
		"justfile",
		"Justfile",
		"Makefile",
		"config/tillr/gate-policy.json",
		"tools/gate/checks/",
	}

	var b strings.Builder
	b.WriteString("# repo:build-contract\n\n")

	// 1. Taskfile & recipes
	taskfile, recipes := detectTaskfileRecipes(repoRoot)
	b.WriteString("## Taskfile\n")
	if taskfile == "" {
		b.WriteString("- none detected\n")
	} else {
		fmt.Fprintf(&b, "- file: `%s`\n", taskfile)
		highlight := filterKeyRecipes(recipes, []string{"format", "fast-checks", "pack-sync", "check", "lint", "test", "done"})
		if len(highlight) > 0 {
			fmt.Fprintf(&b, "- key recipes: %s\n", strings.Join(highlight, ", "))
		}
		if len(recipes) > 0 {
			const maxRecipes = 40
			shown := recipes
			extra := 0
			if len(shown) > maxRecipes {
				extra = len(shown) - maxRecipes
				shown = shown[:maxRecipes]
			}
			fmt.Fprintf(&b, "- recipes (%d): %s", len(recipes), strings.Join(shown, ", "))
			if extra > 0 {
				fmt.Fprintf(&b, " (+%d more)", extra)
			}
			b.WriteByte('\n')
		}
	}

	// 2. Git identity status
	b.WriteString("\n## Git Identity\n")
	name, nameOK := gitConfigValue(ctx, repoRoot, "user.name")
	email, emailOK := gitConfigValue(ctx, repoRoot, "user.email")
	if nameOK && emailOK {
		fmt.Fprintf(&b, "- user.name: configured (%s)\n", name)
		fmt.Fprintf(&b, "- user.email: configured (%s)\n", email)
	} else {
		fmt.Fprintf(&b, "- user.name: %s\n", configuredStatus(nameOK, name))
		fmt.Fprintf(&b, "- user.email: %s\n", configuredStatus(emailOK, email))
	}

	// 3. Gate summary (optional)
	gateLines := summarizeGateConfig(repoRoot)
	if len(gateLines) > 0 {
		b.WriteString("\n## Gate\n")
		for _, line := range gateLines {
			fmt.Fprintf(&b, "- %s\n", line)
		}
	}

	return makeLeafSnapshot(LeafBuildContract, baseSHA, watchPaths, b.String()), nil
}

func configuredStatus(ok bool, val string) string {
	if !ok {
		return "unset"
	}
	return "configured (" + val + ")"
}

var (
	justRecipeRe = regexp.MustCompile(`^([a-zA-Z0-9][a-zA-Z0-9_-]*)(?:\s+[^:=]*)?:(?:\s|$)`)
	makeTargetRe = regexp.MustCompile(`^([a-zA-Z0-9][a-zA-Z0-9_.-]*):(?:\s|$)`)
)

func detectTaskfileRecipes(repoRoot string) (string, []string) {
	candidates := []struct {
		name   string
		isMake bool
	}{
		{".justfile", false},
		{"justfile", false},
		{"Justfile", false},
		{"Makefile", true},
	}
	for _, c := range candidates {
		full := filepath.Join(repoRoot, c.name)
		data, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		var recipes []string
		seen := make(map[string]bool)
		sc := bufio.NewScanner(bytes.NewReader(data))
		for sc.Scan() {
			line := sc.Text()
			if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
				continue
			}
			var m []string
			if c.isMake {
				if strings.HasPrefix(line, ".") {
					continue
				}
				m = makeTargetRe.FindStringSubmatch(line)
			} else {
				if strings.Contains(line, ":=") {
					continue
				}
				m = justRecipeRe.FindStringSubmatch(line)
			}
			if len(m) == 2 && !seen[m[1]] {
				seen[m[1]] = true
				recipes = append(recipes, m[1])
			}
		}
		return c.name, recipes
	}
	return "", nil
}

func filterKeyRecipes(recipes, keys []string) []string {
	have := make(map[string]bool, len(recipes))
	for _, r := range recipes {
		have[r] = true
	}
	var out []string
	for _, k := range keys {
		if have[k] {
			out = append(out, "`"+k+"`")
		}
	}
	return out
}

func gitConfigValue(ctx context.Context, repoRoot, key string) (string, bool) {
	cmd := exec.CommandContext(ctx, "git", "-C", repoRoot, "config", "--get", key)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return "", false
	}
	val := strings.TrimSpace(stdout.String())
	if val == "" {
		return "", false
	}
	return val, true
}

func summarizeGateConfig(repoRoot string) []string {
	var lines []string
	policyPath := filepath.Join(repoRoot, "config", "tillr", "gate-policy.json")
	if data, err := os.ReadFile(policyPath); err == nil {
		var pol struct {
			LandingStrategy string `json:"landing_strategy"`
			AutoRevert      bool   `json:"auto_revert"`
			LaneBase        string `json:"lane_base"`
			RedCap          struct {
				Enabled bool `json:"enabled"`
			} `json:"red_cap"`
			TestBudgets struct {
				PreGateBudgetMS int `json:"pre_gate_budget_ms"`
			} `json:"test_budgets"`
		}
		if err := json.Unmarshal(data, &pol); err == nil {
			lines = append(lines, fmt.Sprintf("policy (`config/tillr/gate-policy.json`): landing_strategy=%q, auto_revert=%v, lane_base=%q, red_cap=%v, pre_gate_budget_ms=%d",
				pol.LandingStrategy, pol.AutoRevert, pol.LaneBase, pol.RedCap.Enabled, pol.TestBudgets.PreGateBudgetMS))
		}
	}

	checksDir := filepath.Join(repoRoot, "tools", "gate", "checks")
	if entries, err := os.ReadDir(checksDir); err == nil {
		var names []string
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
				names = append(names, strings.TrimSuffix(e.Name(), ".json"))
			}
		}
		sort.Strings(names)
		if len(names) > 0 {
			const maxShow = 25
			shown := names
			extra := 0
			if len(shown) > maxShow {
				extra = len(shown) - maxShow
				shown = shown[:maxShow]
			}
			line := fmt.Sprintf("checks (`tools/gate/checks/`, %d): %s", len(names), strings.Join(shown, ", "))
			if extra > 0 {
				line += fmt.Sprintf(" (+%d more)", extra)
			}
			lines = append(lines, line)
		}
	}
	return lines
}

// BuildRepoTreeAndPackages builds the `repo:tree-and-packages` leaf: compact directory tree,
// Go modules (`go.mod`), and per-package symbol/test-name index.
func BuildRepoTreeAndPackages(ctx context.Context, repoRoot, baseSHA string) (Snapshot, error) {
	if strings.TrimSpace(repoRoot) == "" {
		return Snapshot{}, errors.New("contextdag: repo_root is required")
	}
	watchPaths := []string{"**/*.go", "**/go.mod", "go.mod"}

	dirs := collectDirTree(repoRoot, defaultTreeMaxDepth, defaultMaxTreeEntries)
	mods := collectGoModules(repoRoot)
	pkgs := collectGoPackages(ctx, repoRoot)

	var b strings.Builder
	b.WriteString("# repo:tree-and-packages\n\n")

	b.WriteString("## Directory Tree\n")
	if len(dirs) == 0 {
		b.WriteString("- (empty)\n")
	} else {
		for _, d := range dirs {
			fmt.Fprintf(&b, "- `%s/`\n", d)
		}
	}

	if len(mods) > 0 {
		b.WriteString("\n## Go Modules\n")
		for _, m := range mods {
			if m.GoVersion != "" {
				fmt.Fprintf(&b, "- `%s`: `%s` (go %s)\n", m.Dir, m.Module, m.GoVersion)
			} else {
				fmt.Fprintf(&b, "- `%s`: `%s`\n", m.Dir, m.Module)
			}
		}
	}

	if len(pkgs) > 0 {
		b.WriteString("\n## Packages\n")
		for _, p := range pkgs {
			fmt.Fprintf(&b, "### `%s` (`package %s`)\n", p.Dir, p.PkgName)
			if len(p.Symbols) > 0 {
				fmt.Fprintf(&b, "- symbols: %s\n", formatBoundedList(p.Symbols, defaultMaxSymbolsPerPkg))
			}
			if len(p.Tests) > 0 {
				fmt.Fprintf(&b, "- tests: %s\n", formatBoundedList(p.Tests, defaultMaxTestsPerPkg))
			}
		}
	}

	return makeLeafSnapshot(LeafTreeAndPackages, baseSHA, watchPaths, b.String()), nil
}

func isIgnoredWalkDir(name string) bool {
	if name == "." || name == ".." {
		return false
	}
	if strings.HasPrefix(name, ".") {
		return true
	}
	switch name {
	case "node_modules", "vendor", "dist", "build", "target":
		return true
	}
	return false
}

func collectDirTree(repoRoot string, maxDepth, maxEntries int) []string {
	var dirs []string
	_ = filepath.WalkDir(repoRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}
		if p == repoRoot {
			return nil
		}
		if isIgnoredWalkDir(d.Name()) {
			return filepath.SkipDir
		}
		rel, err := filepath.Rel(repoRoot, p)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		depth := strings.Count(rel, "/") + 1
		if depth > maxDepth {
			return filepath.SkipDir
		}
		dirs = append(dirs, rel)
		if len(dirs) >= maxEntries {
			return filepath.SkipAll
		}
		return nil
	})
	sort.Strings(dirs)
	return dirs
}

type goModInfo struct {
	Dir       string
	Module    string
	GoVersion string
}

func collectGoModules(repoRoot string) []goModInfo {
	var mods []goModInfo
	_ = filepath.WalkDir(repoRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != repoRoot && isIgnoredWalkDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() != "go.mod" {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		relDir, err := filepath.Rel(repoRoot, filepath.Dir(p))
		if err != nil {
			return nil
		}
		relDir = filepath.ToSlash(relDir)
		info := goModInfo{Dir: relDir}
		sc := bufio.NewScanner(bytes.NewReader(data))
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if strings.HasPrefix(line, "module ") {
				info.Module = strings.TrimSpace(strings.TrimPrefix(line, "module "))
			} else if strings.HasPrefix(line, "go ") {
				info.GoVersion = strings.TrimSpace(strings.TrimPrefix(line, "go "))
			}
		}
		if info.Module != "" {
			mods = append(mods, info)
		}
		return nil
	})
	sort.Slice(mods, func(i, j int) bool { return mods[i].Dir < mods[j].Dir })
	return mods
}

type goPackageIndex struct {
	Dir     string
	PkgName string
	Symbols []string
	Tests   []string
}

func collectGoPackages(ctx context.Context, repoRoot string) []goPackageIndex {
	type acc struct {
		pkgName string
		symbols map[string]bool
		tests   map[string]bool
	}
	byDir := make(map[string]*acc)
	fset := token.NewFileSet()

	_ = filepath.WalkDir(repoRoot, func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != repoRoot && isIgnoredWalkDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}
		relDir, err := filepath.Rel(repoRoot, filepath.Dir(p))
		if err != nil {
			return nil
		}
		relDir = filepath.ToSlash(relDir)

		f, err := parser.ParseFile(fset, p, nil, 0)
		if err != nil {
			return nil
		}
		entry, ok := byDir[relDir]
		if !ok {
			entry = &acc{
				pkgName: f.Name.Name,
				symbols: make(map[string]bool),
				tests:   make(map[string]bool),
			}
			byDir[relDir] = entry
		}
		isTest := strings.HasSuffix(d.Name(), "_test.go")
		for _, decl := range f.Decls {
			switch dt := decl.(type) {
			case *ast.FuncDecl:
				name := dt.Name.Name
				if isTest {
					if strings.HasPrefix(name, "Test") && len(name) > 4 {
						entry.tests[name] = true
					}
					continue
				}
				if ast.IsExported(name) && dt.Recv == nil {
					entry.symbols[name] = true
				}
			case *ast.GenDecl:
				if isTest {
					continue
				}
				for _, spec := range dt.Specs {
					if ts, ok := spec.(*ast.TypeSpec); ok && ast.IsExported(ts.Name.Name) {
						entry.symbols[ts.Name.Name] = true
					}
				}
			}
		}
		return nil
	})

	out := make([]goPackageIndex, 0, len(byDir))
	for dir, a := range byDir {
		syms := mapKeysSorted(a.symbols)
		tests := mapKeysSorted(a.tests)
		if len(syms) == 0 && len(tests) == 0 {
			continue
		}
		out = append(out, goPackageIndex{
			Dir:     dir,
			PkgName: a.pkgName,
			Symbols: syms,
			Tests:   tests,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Dir < out[j].Dir })
	return out
}

func mapKeysSorted(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func formatBoundedList(items []string, maxItems int) string {
	if len(items) <= maxItems {
		return strings.Join(items, ", ")
	}
	return fmt.Sprintf("%s (+%d more)", strings.Join(items[:maxItems], ", "), len(items)-maxItems)
}

// BuildDocsIndex builds the `docs:index` leaf: frontmatter (`status`, `stage`), title,
// H2 anchors, and `OQ-*` ledger IDs across `docs/`, plus operating-rulings TOC and
// roadmap priority summary when present.
func BuildDocsIndex(ctx context.Context, repoRoot, baseSHA string) (Snapshot, error) {
	if strings.TrimSpace(repoRoot) == "" {
		return Snapshot{}, errors.New("contextdag: repo_root is required")
	}
	watchPaths := []string{"docs/"}
	docsDir := filepath.Join(repoRoot, "docs")

	var docFiles []string
	if info, err := os.Stat(docsDir); err == nil && info.IsDir() {
		_ = filepath.WalkDir(docsDir, func(p string, d fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if p != docsDir && isIgnoredWalkDir(d.Name()) {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.HasSuffix(d.Name(), ".md") {
				rel, err := filepath.Rel(repoRoot, p)
				if err == nil {
					docFiles = append(docFiles, filepath.ToSlash(rel))
				}
			}
			return nil
		})
	}
	sort.Strings(docFiles)

	var b strings.Builder
	b.WriteString("# docs:index\n\n")

	if len(docFiles) == 0 {
		b.WriteString("- no markdown files under `docs/`\n")
		return makeLeafSnapshot(LeafDocsIndex, baseSHA, watchPaths, b.String()), nil
	}

	b.WriteString("## Documents\n")
	for _, rel := range docFiles {
		data, err := os.ReadFile(filepath.Join(repoRoot, rel))
		if err != nil {
			continue
		}
		meta := parseDocMetadata(string(data))
		fmt.Fprintf(&b, "- `%s`", rel)
		if meta.Title != "" {
			fmt.Fprintf(&b, " — %s", meta.Title)
		}
		var attrs []string
		if meta.Status != "" {
			attrs = append(attrs, "status="+meta.Status)
		}
		if meta.Stage != "" {
			attrs = append(attrs, "stage="+meta.Stage)
		}
		if len(attrs) > 0 {
			fmt.Fprintf(&b, " [%s]", strings.Join(attrs, ", "))
		}
		b.WriteByte('\n')
		if len(meta.H2Anchors) > 0 {
			fmt.Fprintf(&b, "  - headings: %s\n", formatBoundedList(meta.H2Anchors, 12))
		}
		if len(meta.OQs) > 0 {
			fmt.Fprintf(&b, "  - open-questions: %s\n", formatBoundedList(meta.OQs, 15))
		}
	}

	// Operating rulings TOC (optional)
	rulingsPath := filepath.Join(repoRoot, "docs", "reference", "operating-rulings.md")
	if data, err := os.ReadFile(rulingsPath); err == nil {
		toc := extractHeadings(string(data), 2, 3)
		if len(toc) > 0 {
			b.WriteString("\n## Operating Rulings TOC (`docs/reference/operating-rulings.md`)\n")
			for _, h := range toc {
				fmt.Fprintf(&b, "- %s\n", h)
			}
		}
	}

	// Roadmap priority summary (optional)
	roadmapPath := filepath.Join(repoRoot, "docs", "tillr", "roadmap.md")
	if data, err := os.ReadFile(roadmapPath); err == nil {
		summary := extractRoadmapPrioritySummary(string(data))
		if len(summary) > 0 {
			b.WriteString("\n## Roadmap Priority Summary (`docs/tillr/roadmap.md`)\n")
			for _, line := range summary {
				fmt.Fprintf(&b, "- %s\n", line)
			}
		}
	}

	return makeLeafSnapshot(LeafDocsIndex, baseSHA, watchPaths, b.String()), nil
}

// BuildDocsRulingsRoadmap builds the `docs:rulings-roadmap` deterministic leaf: a compact
// digest of settled operating rulings, landing principles, and roadmap priority order.
func BuildDocsRulingsRoadmap(_ context.Context, repoRoot, baseSHA string) (Snapshot, error) {
	if strings.TrimSpace(repoRoot) == "" {
		return Snapshot{}, errors.New("contextdag: repo_root is required")
	}
	watchPaths := []string{
		"docs/reference/operating-rulings.md",
		"docs/design/landing-principles.md",
		"docs/tillr/roadmap.md",
		"docs/roadmap.md",
	}

	var b strings.Builder
	b.WriteString("# docs:rulings-roadmap\n\n")

	wroteAny := false
	rulingsPath := filepath.Join(repoRoot, "docs", "reference", "operating-rulings.md")
	if data, err := os.ReadFile(rulingsPath); err == nil {
		toc := extractHeadings(string(data), 2, 3)
		if len(toc) > 0 {
			wroteAny = true
			b.WriteString("## Operating Rulings (`docs/reference/operating-rulings.md`)\n")
			for _, h := range toc {
				fmt.Fprintf(&b, "- %s\n", h)
			}
		}
	}

	principlesPath := filepath.Join(repoRoot, "docs", "design", "landing-principles.md")
	if data, err := os.ReadFile(principlesPath); err == nil {
		toc := extractHeadings(string(data), 2, 2)
		if len(toc) > 0 {
			wroteAny = true
			if b.Len() > len("# docs:rulings-roadmap\n\n") {
				b.WriteByte('\n')
			}
			b.WriteString("## Landing Principles (`docs/design/landing-principles.md`)\n")
			for _, h := range toc {
				fmt.Fprintf(&b, "- %s\n", h)
			}
		}
	}

	for _, rel := range []string{"docs/tillr/roadmap.md", "docs/roadmap.md"} {
		roadmapPath := filepath.Join(repoRoot, filepath.FromSlash(rel))
		if data, err := os.ReadFile(roadmapPath); err == nil {
			summary := extractRoadmapPrioritySummary(string(data))
			toc := extractHeadings(string(data), 2, 2)
			if len(summary) > 0 || len(toc) > 0 {
				wroteAny = true
				if b.Len() > len("# docs:rulings-roadmap\n\n") {
					b.WriteByte('\n')
				}
				fmt.Fprintf(&b, "## Roadmap (`%s`)\n", rel)
				for _, line := range summary {
					fmt.Fprintf(&b, "- %s\n", line)
				}
				for _, h := range toc {
					fmt.Fprintf(&b, "- heading: %s\n", h)
				}
			}
			break
		}
	}

	if !wroteAny {
		b.WriteString("- no rulings or roadmap files found\n")
	}

	return makeLeafSnapshot(LeafRulingsRoadmap, baseSHA, watchPaths, b.String()), nil
}

// LoadOrBuildRulingsRoadmap returns the `docs:rulings-roadmap` digest, reading from
// cacheRoot's Tier-2 store when fresh at headSHA and otherwise building from repoRoot.
func LoadOrBuildRulingsRoadmap(ctx context.Context, cacheRoot, repoRoot, headSHA string) (Snapshot, error) {
	if strings.TrimSpace(repoRoot) == "" {
		repoRoot = cacheRoot
	}
	if strings.TrimSpace(cacheRoot) != "" && strings.TrimSpace(headSHA) != "" {
		st := NewStore(cacheRoot)
		if snap, ok, err := st.Get(LeafRulingsRoadmap, ""); err == nil && ok {
			if stale, sErr := st.CheckStaleness(ctx, snap, headSHA); sErr == nil && !stale.Stale {
				return snap, nil
			}
		}
	}
	snap, err := BuildDocsRulingsRoadmap(ctx, repoRoot, headSHA)
	if err != nil {
		return Snapshot{}, err
	}
	if strings.TrimSpace(cacheRoot) != "" && strings.TrimSpace(headSHA) != "" {
		_, _ = NewStore(cacheRoot).Put(snap)
	}
	return snap, nil
}

type docMetadata struct {
	Title     string
	Status    string
	Stage     string
	H2Anchors []string
	OQs       []string
}

var oqIDRe = regexp.MustCompile(`\bOQ-[A-Z0-9]+\b`)

func parseDocMetadata(content string) docMetadata {
	var meta docMetadata
	body := content

	// Parse YAML frontmatter if present.
	if strings.HasPrefix(content, "---\n") || strings.HasPrefix(content, "---\r\n") {
		lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
		for i := 1; i < len(lines); i++ {
			if strings.TrimSpace(lines[i]) == "---" {
				body = strings.Join(lines[i+1:], "\n")
				break
			}
			if k, v, ok := strings.Cut(lines[i], ":"); ok {
				key := strings.TrimSpace(k)
				val := strings.Trim(strings.TrimSpace(v), `"'`)
				switch key {
				case "title":
					meta.Title = val
				case "status":
					meta.Status = val
				case "stage":
					meta.Stage = val
				}
			}
		}
	}

	oqSeen := make(map[string]bool)
	inFence := false
	sc := bufio.NewScanner(strings.NewReader(body))
	for sc.Scan() {
		line := sc.Text()
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~~") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if meta.Title == "" && strings.HasPrefix(trimmed, "# ") {
			meta.Title = strings.TrimSpace(strings.TrimPrefix(trimmed, "# "))
		}
		if strings.HasPrefix(trimmed, "## ") {
			heading := strings.TrimSpace(strings.TrimPrefix(trimmed, "## "))
			if heading != "" {
				meta.H2Anchors = append(meta.H2Anchors, "#"+githubHeadingAnchor(heading))
			}
		}
		for _, match := range oqIDRe.FindAllString(line, -1) {
			if !oqSeen[match] {
				oqSeen[match] = true
				meta.OQs = append(meta.OQs, match)
			}
		}
	}
	return meta
}

func githubHeadingAnchor(heading string) string {
	s := strings.ToLower(stripHTMLTags(heading))
	var b strings.Builder
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_':
			b.WriteRune(r)
		case r == ' ':
			b.WriteByte('-')
		}
	}
	return b.String()
}

func stripHTMLTags(s string) string {
	var b strings.Builder
	inTag := false
	for _, r := range s {
		if r == '<' {
			inTag = true
			continue
		}
		if r == '>' {
			inTag = false
			continue
		}
		if !inTag {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func extractHeadings(content string, minLevel, maxLevel int) []string {
	var out []string
	inFence := false
	sc := bufio.NewScanner(strings.NewReader(content))
	for sc.Scan() {
		trimmed := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~~") {
			inFence = !inFence
			continue
		}
		if inFence || !strings.HasPrefix(trimmed, "#") {
			continue
		}
		level := 0
		for level < len(trimmed) && trimmed[level] == '#' {
			level++
		}
		if level < minLevel || level > maxLevel || level >= len(trimmed) || trimmed[level] != ' ' {
			continue
		}
		text := strings.TrimSpace(trimmed[level+1:])
		if text != "" {
			out = append(out, fmt.Sprintf("%s (`#%s`)", text, githubHeadingAnchor(text)))
		}
	}
	return out
}

func extractRoadmapPrioritySummary(content string) []string {
	var out []string
	inPrioritySection := false
	sc := bufio.NewScanner(strings.NewReader(content))
	for sc.Scan() {
		trimmed := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(trimmed, "## ") {
			heading := strings.TrimSpace(strings.TrimPrefix(trimmed, "## "))
			if strings.Contains(strings.ToLower(heading), "current priority") {
				inPrioritySection = true
				continue
			}
			if inPrioritySection {
				break
			}
		}
		if inPrioritySection && isNumberedListItem(trimmed) {
			out = append(out, trimmed)
		}
	}
	if len(out) > 0 {
		return out
	}
	// Fallback to H2 sections if no Current Priority section exists.
	return extractHeadings(content, 2, 2)
}

func isNumberedListItem(s string) bool {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	return i > 0 && i < len(s) && s[i] == '.'
}

// BuildSeatIntakeRules builds the `seat:intake-rules` leaf: compact digest of
// `config/tillr/request-flaws.json` and `config/tillr/deny-list.json` when present.
// Missing optional files degrade gracefully to omitted sections.
func BuildSeatIntakeRules(_ context.Context, repoRoot, baseSHA string) (Snapshot, error) {
	if strings.TrimSpace(repoRoot) == "" {
		return Snapshot{}, errors.New("contextdag: repo_root is required")
	}
	watchPaths := []string{
		"config/tillr/request-flaws.json",
		"config/tillr/deny-list.json",
	}

	var b strings.Builder
	b.WriteString("# seat:intake-rules\n")

	flawsPath := filepath.Join(repoRoot, "config", "tillr", "request-flaws.json")
	if data, err := os.ReadFile(flawsPath); err == nil {
		var parsed struct {
			Flaws []struct {
				ID        string `json:"id"`
				Title     string `json:"title"`
				Amendable bool   `json:"amendable"`
			} `json:"flaws"`
		}
		if err := json.Unmarshal(data, &parsed); err == nil && len(parsed.Flaws) > 0 {
			b.WriteString("\n## Request Flaws\n")
			for _, f := range parsed.Flaws {
				amend := "non-amendable"
				if f.Amendable {
					amend = "amendable"
				}
				fmt.Fprintf(&b, "- `%s` (%s): %s\n", f.ID, amend, f.Title)
			}
		}
	}

	denyPath := filepath.Join(repoRoot, "config", "tillr", "deny-list.json")
	if data, err := os.ReadFile(denyPath); err == nil {
		var parsed struct {
			Entries []struct {
				Path    string `json:"path"`
				Content string `json:"content"`
				Reason  string `json:"reason"`
			} `json:"entries"`
		}
		if err := json.Unmarshal(data, &parsed); err == nil && len(parsed.Entries) > 0 {
			b.WriteString("\n## Deny List\n")
			for _, e := range parsed.Entries {
				target := e.Path
				kind := "path"
				if target == "" && e.Content != "" {
					target = e.Content
					kind = "content"
				}
				fmt.Fprintf(&b, "- %s `%s`: %s\n", kind, target, e.Reason)
			}
		}
	}

	return makeLeafSnapshot(LeafIntakeRules, baseSHA, watchPaths, b.String()), nil
}

// BuildOpsOpenDefects builds the `ops:open-defects` leaf: bounded list of open
// `in-queue`/`blocked` items and active alarms from the tillr store.
// If the store file does not exist, it degrades gracefully to an empty/omitted section.
func BuildOpsOpenDefects(ctx context.Context, opts LeafOptions) (Snapshot, error) {
	if strings.TrimSpace(opts.RepoRoot) == "" {
		return Snapshot{}, errors.New("contextdag: repo_root is required")
	}
	storePath := opts.StorePath
	if storePath == "" {
		storePath = filepath.Join(opts.RepoRoot, ".tillr", "state.db")
	}
	maxItems := opts.MaxOpenItems
	if maxItems <= 0 {
		maxItems = defaultMaxOpenItems
	}
	maxAlarms := opts.MaxActiveAlarms
	if maxAlarms <= 0 {
		maxAlarms = defaultMaxActiveAlarms
	}

	var b strings.Builder
	b.WriteString("# ops:open-defects\n")

	if _, err := os.Stat(storePath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return makeLeafSnapshot(LeafOpenDefects, opts.BaseSHA, []string{}, b.String()), nil
		}
		return Snapshot{}, fmt.Errorf("contextdag: stat store: %w", err)
	}

	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return Snapshot{}, fmt.Errorf("contextdag: open store: %w", err)
	}
	defer func() { _ = s.Close() }()

	type itemRow struct {
		ID        string
		State     string
		Title     string
		WaitingOn string
		Rank      string
	}
	type alarmRow struct {
		AlertID  string
		RuleID   string
		Subject  string
		State    string
		Severity string
	}

	var openItems []itemRow
	var totalOpenItems int
	var activeAlarms []alarmRow
	var totalActiveAlarms int
	var baseEventSeq int64

	err = s.ReadTx(ctx, func(r *store.Reader) error {
		if tableExists(r, "events") {
			if err := r.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM events`).Scan(&baseEventSeq); err != nil {
				return err
			}
		}
		if tableExists(r, "items") {
			if err := r.QueryRow(`SELECT count(*) FROM items WHERE state IN ('in-queue', 'blocked')`).Scan(&totalOpenItems); err != nil {
				return err
			}
			hasWaiting := tableHasColumn(r, "items", "waiting_on")
			hasRank := tableHasColumn(r, "items", "rank")
			waitingExpr := `''`
			if hasWaiting {
				waitingExpr = `COALESCE(waiting_on, '')`
			}
			rankExpr := `''`
			orderExpr := `item_id ASC`
			if hasRank {
				rankExpr = `COALESCE(rank, '')`
				orderExpr = `CASE WHEN rank = '' THEN 1 ELSE 0 END, rank ASC, item_id ASC`
			}
			q := fmt.Sprintf(`SELECT item_id, state, COALESCE(title, ''), %s, %s FROM items WHERE state IN ('in-queue', 'blocked') ORDER BY %s LIMIT ?`,
				waitingExpr, rankExpr, orderExpr)
			rows, err := r.Query(q, maxItems)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var it itemRow
				if err := rows.Scan(&it.ID, &it.State, &it.Title, &it.WaitingOn, &it.Rank); err != nil {
					return err
				}
				openItems = append(openItems, it)
			}
			if err := rows.Err(); err != nil {
				return err
			}
		}

		if tableExists(r, "alert_episodes") {
			if err := r.QueryRow(`SELECT count(*) FROM alert_episodes WHERE state IN ('open', 'acknowledged')`).Scan(&totalActiveAlarms); err != nil {
				return err
			}
			rows, err := r.Query(`SELECT alert_id, rule_id, subject_key, state, severity FROM alert_episodes WHERE state IN ('open', 'acknowledged') ORDER BY last_observed_at DESC, alert_id ASC LIMIT ?`, maxAlarms)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var al alarmRow
				if err := rows.Scan(&al.AlertID, &al.RuleID, &al.Subject, &al.State, &al.Severity); err != nil {
					return err
				}
				activeAlarms = append(activeAlarms, al)
			}
			if err := rows.Err(); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return Snapshot{}, fmt.Errorf("contextdag: query store: %w", err)
	}

	if len(openItems) > 0 {
		fmt.Fprintf(&b, "\n## Open Items (%d total, showing %d)\n", totalOpenItems, len(openItems))
		for _, it := range openItems {
			fmt.Fprintf(&b, "- `%s` [%s]", it.ID, it.State)
			if it.Rank != "" {
				fmt.Fprintf(&b, " (rank=%s)", it.Rank)
			}
			if it.WaitingOn != "" {
				fmt.Fprintf(&b, " (waiting_on=%s)", it.WaitingOn)
			}
			if it.Title != "" {
				fmt.Fprintf(&b, ": %s", it.Title)
			}
			b.WriteByte('\n')
		}
	}

	if len(activeAlarms) > 0 {
		fmt.Fprintf(&b, "\n## Active Alarms (%d total, showing %d)\n", totalActiveAlarms, len(activeAlarms))
		for _, al := range activeAlarms {
			fmt.Fprintf(&b, "- `%s` [%s/%s] rule=`%s` subject=`%s`\n", al.AlertID, al.State, al.Severity, al.RuleID, al.Subject)
		}
	}

	snap := makeLeafSnapshot(LeafOpenDefects, opts.BaseSHA, []string{}, b.String())
	snap.BaseEventSeq = baseEventSeq
	return snap, nil
}

func tableExists(r *store.Reader, name string) bool {
	var n int
	err := r.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&n)
	return err == nil && n > 0
}

func tableHasColumn(r *store.Reader, table, col string) bool {
	var name string
	err := r.QueryRow(`SELECT name FROM pragma_table_info(?) WHERE name=?`, table, col).Scan(&name)
	return err == nil && name == col && err != sql.ErrNoRows
}
