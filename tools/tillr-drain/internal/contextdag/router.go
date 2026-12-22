package contextdag

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// topicOverviewDependsOn lists the deterministic leaves every planned topic-overview digest summarizes.
var topicOverviewDependsOn = []string{LeafTreeAndPackages, LeafDocsIndex}

// defaultDependsOn returns the built-in upstream leaves for nodeID, or nil when it has none.
func defaultDependsOn(nodeID string) []string {
	if nodeID == "topic-overview" {
		return slices.Clone(topicOverviewDependsOn)
	}
	return nil
}

// topicOverviewQuestion is the parameterized question a topic-overview digest answers.
func topicOverviewQuestion(topic string) string {
	return fmt.Sprintf("What does a seat need to know about topic %s, based on the upstream repository and docs leaves? Summarize the current state in a few sentences.", topic)
}

// applyPlanDefaults fills DependsOn, Question and MaxBytes on a planned node without overriding
// values already set. LLM digests default to the node byte cap; deterministic leaves stay
// uncapped (0) so a large leaf is never rejected for lacking an explicit NodeOverride.MaxBytes.
func applyPlanDefaults(cfg Config, pn PlannedNode) PlannedNode {
	if len(pn.DependsOn) == 0 {
		pn.DependsOn = defaultDependsOn(pn.NodeID)
	}
	if pn.Question == "" && pn.NodeID == "topic-overview" {
		pn.Question = topicOverviewQuestion(pn.Params["topic"])
	}
	if pn.MaxBytes <= 0 && pn.Kind == NodeKindLLMDigest {
		pn.MaxBytes = cfg.EffectiveNodeMaxBytes(pn.NodeID)
	}
	return pn
}

// RouteInput describes an item or subject being routed to Context DAG nodes.
type RouteInput struct {
	RepoRoot     string
	CacheRoot    string // optional; defaults to RepoRoot
	Seat         string
	Title        string
	Body         string
	ExplicitTags []string
	TouchedPaths []string
	SourceDoc    string
	StorePath    string
}

// PlannedNode is a Context DAG node selected for a seat by the topic router.
type PlannedNode struct {
	NodeID     string
	Params     map[string]string
	ParamsHash string
	Kind       NodeKind
	WatchPaths []string
	Priority   int
	Required   bool
	SourceTag  string
	DependsOn  []string
	Question   string
	MaxBytes   int
}

// BundleEntry is one rendered context node ready for per-seat budget assembly.
type BundleEntry struct {
	NodeID       string
	ParamsHash   string
	Priority     int
	Required     bool
	Content      string
	BaseSHA      string
	DeltaSummary string
	DeltaCommits int
}

// Bundle is the budget-enforced preloaded context payload for a seat.
type Bundle struct {
	Seat           string
	BudgetBytes    int
	TotalBytes     int
	Truncated      bool
	IncludedNodes  []string
	DroppedNodes   []string
	TruncatedNodes []string
	Warnings       []string
	Rendered       string
	CacheHits      int
	CacheMisses    int
	SkippedNodes   int
	DeltaBytes     int
	DeltaCommits   int
}

var (
	pathTokenRe = regexp.MustCompile(`(?:[A-Za-z0-9._-]+/)+[A-Za-z0-9._-]+(?:#[A-Za-z0-9._-]+)?`)
	sourceExtRe = regexp.MustCompile(`\.[A-Za-z0-9]{1,8}$`)
)

// DeriveTags derives ordered, deduplicated topic tags from explicit tags,
// design doc frontmatter, touched/mentioned file paths, and config TopicRules.
func DeriveTags(input RouteInput, cfg Config) []string {
	var tags []string
	seen := make(map[string]bool)
	addTag := func(tag string) {
		tag = strings.TrimSpace(tag)
		if tag == "" || seen[tag] {
			return
		}
		seen[tag] = true
		tags = append(tags, tag)
	}

	for _, t := range input.ExplicitTags {
		addTag(t)
	}

	paths := collectCandidatePaths(input)
	for _, p := range paths {
		if slug, ok := designPairSlug(p); ok {
			addTag("docs:design-pair:" + slug)
			if input.RepoRoot != "" {
				for _, ft := range readDesignPairFrontmatterTags(input.RepoRoot, slug) {
					addTag(ft)
				}
			}
		} else if input.RepoRoot != "" && strings.HasSuffix(p, ".md") {
			for _, ft := range readDocFrontmatterTags(filepath.Join(input.RepoRoot, filepath.FromSlash(p))) {
				addTag(ft)
			}
		}

		if pkgTag, ok := derivePackageTag(input.RepoRoot, p); ok {
			addTag(pkgTag)
		}
	}

	searchText := strings.ToLower(input.Title + "\n" + input.Body)
	for _, rule := range cfg.TopicRules {
		if strings.TrimSpace(rule.Tag) == "" {
			continue
		}
		matched := false
		for _, prefix := range rule.PathPrefixes {
			normPrefix := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(prefix)), "./")
			if normPrefix == "" {
				continue
			}
			for _, p := range paths {
				if strings.HasPrefix(p, normPrefix) {
					matched = true
					break
				}
			}
			if matched {
				break
			}
		}
		if !matched {
			for _, kw := range rule.Keywords {
				kw = strings.ToLower(strings.TrimSpace(kw))
				if kw != "" && strings.Contains(searchText, kw) {
					matched = true
					break
				}
			}
		}
		if matched {
			addTag(rule.Tag)
		}
	}

	return tags
}

// PlanNodes resolves the ordered set of Context DAG nodes for input under cfg.
func PlanNodes(input RouteInput, cfg Config) []PlannedNode {
	tags := DeriveTags(input, cfg)

	ruleByTag := make(map[string]TopicRule, len(cfg.TopicRules))
	for _, r := range cfg.TopicRules {
		ruleByTag[r.Tag] = r
	}

	type nodeKey struct {
		id   string
		hash string
	}
	selected := make(map[nodeKey]PlannedNode)
	addNode := func(pn PlannedNode) {
		if cfg.IsNodeDisabled(input.Seat, pn.NodeID) {
			return
		}
		if ov, ok := cfg.Nodes[pn.NodeID]; ok {
			if ov.Kind != "" {
				pn.Kind = ov.Kind
			}
			if len(ov.WatchPaths) > 0 {
				pn.WatchPaths = append([]string(nil), ov.WatchPaths...)
			}
			if ov.Priority != 0 {
				pn.Priority = ov.Priority
			}
			if len(ov.DependsOn) > 0 {
				pn.DependsOn = slices.Clone(ov.DependsOn)
			}
			if ov.Question != "" {
				pn.Question = ov.Question
			}
			if ov.MaxBytes > 0 {
				pn.MaxBytes = ov.MaxBytes
			}
		}
		if pn.ParamsHash == "" && len(pn.Params) > 0 {
			pn.ParamsHash = hashParams(pn.Params)
		}
		pn = applyPlanDefaults(cfg, pn)
		k := nodeKey{id: pn.NodeID, hash: pn.ParamsHash}
		if existing, ok := selected[k]; ok {
			if pn.Required && !existing.Required {
				existing.Required = true
			}
			if pn.Priority > existing.Priority {
				existing.Priority = pn.Priority
			}
			if len(existing.WatchPaths) == 0 && len(pn.WatchPaths) > 0 {
				existing.WatchPaths = pn.WatchPaths
			}
			if len(existing.DependsOn) == 0 {
				existing.DependsOn = pn.DependsOn
			}
			if existing.Question == "" {
				existing.Question = pn.Question
			}
			if existing.MaxBytes == 0 {
				existing.MaxBytes = pn.MaxBytes
			}
			selected[k] = existing
			return
		}
		selected[k] = pn
	}

	sb := cfg.SeatBudgets[input.Seat]
	for idx, nodeID := range sb.AlwaysInclude {
		kind := NodeKindDeterministic
		if !isBuiltInDeterministicLeaf(nodeID) {
			kind = NodeKindLLMDigest
		}
		addNode(PlannedNode{
			NodeID:   nodeID,
			Kind:     kind,
			Priority: 1000 - idx,
			Required: true,
		})
	}

	for _, tag := range tags {
		if rule, ok := ruleByTag[tag]; ok {
			prio := rule.Priority
			if prio == 0 {
				prio = 500
			}
			for _, nodeID := range rule.Nodes {
				kind := NodeKindLLMDigest
				if isBuiltInDeterministicLeaf(nodeID) {
					kind = NodeKindDeterministic
				}
				addNode(PlannedNode{
					NodeID:    nodeID,
					Kind:      kind,
					Priority:  prio,
					SourceTag: tag,
				})
			}
		}

		switch {
		case strings.HasPrefix(tag, "docs:design-pair:"):
			slug := strings.TrimPrefix(tag, "docs:design-pair:")
			params := map[string]string{"topic": tag}
			addNode(PlannedNode{
				NodeID:     "topic-overview",
				Params:     params,
				ParamsHash: hashParams(params),
				Kind:       NodeKindLLMDigest,
				WatchPaths: []string{
					"docs/design/" + slug + ".md",
					"docs/design/" + slug + "-plan.md",
				},
				Priority:  500,
				SourceTag: tag,
			})
		case strings.HasPrefix(tag, "pkg:"):
			params := map[string]string{"topic": tag}
			addNode(PlannedNode{
				NodeID:     "topic-overview",
				Params:     params,
				ParamsHash: hashParams(params),
				Kind:       NodeKindLLMDigest,
				WatchPaths: packageWatchPaths(tag),
				Priority:   400,
				SourceTag:  tag,
			})
		default:
			if _, ok := cfg.Nodes[tag]; ok {
				addNode(PlannedNode{
					NodeID:    tag,
					Kind:      NodeKindLLMDigest,
					Priority:  350,
					SourceTag: tag,
				})
			} else if _, ok := cfg.Nodes["topic-overview:"+tag]; ok {
				addNode(PlannedNode{
					NodeID:    "topic-overview:" + tag,
					Kind:      NodeKindLLMDigest,
					Priority:  350,
					SourceTag: tag,
				})
			}
		}
	}

	out := make([]PlannedNode, 0, len(selected))
	for _, pn := range selected {
		out = append(out, pn)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Required != out[j].Required {
			return out[i].Required
		}
		if out[i].Priority != out[j].Priority {
			return out[i].Priority > out[j].Priority
		}
		if out[i].NodeID != out[j].NodeID {
			return out[i].NodeID < out[j].NodeID
		}
		return out[i].ParamsHash < out[j].ParamsHash
	})
	return out
}

// AssembleBundle packs candidate context entries within the effective per-seat byte cap,
// dropping lowest-priority entries first and truncating oversized required entries if needed.
func AssembleBundle(seat string, cfg Config, entries []BundleEntry) Bundle {
	budget := cfg.EffectiveSeatMaxBytes(seat)
	bundle := Bundle{
		Seat:        seat,
		BudgetBytes: budget,
	}

	type indexedEntry struct {
		entry BundleEntry
		idx   int
	}
	ordered := make([]indexedEntry, len(entries))
	for i, e := range entries {
		ordered[i] = indexedEntry{entry: e, idx: i}
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].entry.Required != ordered[j].entry.Required {
			return ordered[i].entry.Required
		}
		if ordered[i].entry.Priority != ordered[j].entry.Priority {
			return ordered[i].entry.Priority > ordered[j].entry.Priority
		}
		return ordered[i].idx < ordered[j].idx
	})

	var out strings.Builder
	for _, item := range ordered {
		e := item.entry
		section := formatBundleSection(e)
		sep := ""
		if out.Len() > 0 {
			sep = "\n"
		}

		if out.Len()+len(sep)+len(section) <= budget {
			out.WriteString(sep)
			out.WriteString(section)
			bundle.IncludedNodes = append(bundle.IncludedNodes, e.NodeID)
			bundle.DeltaCommits += e.DeltaCommits
			bundle.DeltaBytes += len(e.DeltaSummary)
			continue
		}

		bundle.Truncated = true
		remaining := budget - out.Len() - len(sep)
		if e.Required && remaining > 0 {
			truncated := truncateSectionToFit(section, remaining)
			if len(truncated) > 0 && out.Len()+len(sep)+len(truncated) <= budget {
				out.WriteString(sep)
				out.WriteString(truncated)
				bundle.IncludedNodes = append(bundle.IncludedNodes, e.NodeID)
				bundle.TruncatedNodes = append(bundle.TruncatedNodes, e.NodeID)
				bundle.DeltaCommits += e.DeltaCommits
				bundle.DeltaBytes += len(e.DeltaSummary)
				bundle.Warnings = append(bundle.Warnings, fmt.Sprintf("truncated required node %s to fit %d-byte seat budget", e.NodeID, budget))
				continue
			}
		}

		bundle.DroppedNodes = append(bundle.DroppedNodes, e.NodeID)
		bundle.Warnings = append(bundle.Warnings, fmt.Sprintf("dropped node %s (%d bytes) exceeding %d-byte seat budget", e.NodeID, len(section), budget))
	}

	bundle.Rendered = out.String()
	bundle.TotalBytes = len(bundle.Rendered)
	return bundle
}

func formatBundleSection(e BundleEntry) string {
	var b strings.Builder
	b.WriteString("### Context: ")
	b.WriteString(e.NodeID)
	if e.BaseSHA != "" {
		b.WriteString(" (as of ")
		b.WriteString(e.BaseSHA)
		b.WriteByte(')')
	}
	b.WriteByte('\n')
	content := strings.TrimSpace(e.Content)
	if content != "" {
		b.WriteString(content)
		b.WriteByte('\n')
	}
	if delta := strings.TrimSpace(e.DeltaSummary); delta != "" {
		b.WriteString("\n#### Delta\n")
		b.WriteString(delta)
		b.WriteByte('\n')
	}
	return b.String()
}

func truncateSectionToFit(section string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(section) <= limit {
		return section
	}
	const marker = "\n...[truncated]\n"
	if limit <= len(marker) {
		return section[:limit]
	}
	cut := limit - len(marker)
	if nl := strings.LastIndexByte(section[:cut], '\n'); nl > 0 {
		cut = nl
	}
	return section[:cut] + marker
}

func collectCandidatePaths(input RouteInput) []string {
	var out []string
	seen := make(map[string]bool)
	addPath := func(raw string) {
		p := cleanRouterPath(raw)
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}

	addPath(input.SourceDoc)
	for _, p := range input.TouchedPaths {
		addPath(p)
	}
	for _, match := range pathTokenRe.FindAllString(input.Title+"\n"+input.Body, -1) {
		addPath(match)
	}
	return out
}

func cleanRouterPath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.Trim(s, "`'\"()[]<>")
	if idx := strings.IndexByte(s, '#'); idx >= 0 {
		s = s[:idx]
	}
	s = strings.TrimRight(s, ".,:;!?")
	s = filepath.ToSlash(s)
	s = strings.TrimPrefix(s, "./")
	s = strings.TrimPrefix(s, "/")
	if s == "" || strings.Contains(s, "://") {
		return ""
	}
	return s
}

func designPairSlug(relPath string) (string, bool) {
	const prefix = "docs/design/"
	if !strings.HasPrefix(relPath, prefix) || !strings.HasSuffix(relPath, ".md") {
		return "", false
	}
	rest := strings.TrimPrefix(relPath, prefix)
	if strings.HasSuffix(rest, "-plan.md") {
		slug := strings.TrimSuffix(rest, "-plan.md")
		return slug, slug != ""
	}
	slug := strings.TrimSuffix(rest, ".md")
	return slug, slug != ""
}

func readDesignPairFrontmatterTags(repoRoot, slug string) []string {
	var tags []string
	seen := make(map[string]bool)
	for _, name := range []string{slug + ".md", slug + "-plan.md"} {
		p := filepath.Join(repoRoot, "docs", "design", filepath.FromSlash(name))
		for _, t := range readDocFrontmatterTags(p) {
			if !seen[t] {
				seen[t] = true
				tags = append(tags, t)
			}
		}
	}
	return tags
}

func readDocFrontmatterTags(filePath string) []string {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil
	}
	return parseFrontmatterTags(string(data))
}

func parseFrontmatterTags(content string) []string {
	norm := strings.ReplaceAll(content, "\r\n", "\n")
	if !strings.HasPrefix(norm, "---\n") {
		return nil
	}
	lines := strings.Split(norm, "\n")
	var tags []string
	inTags := false
	for i := 1; i < len(lines); i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		if trimmed == "---" {
			break
		}
		if inTags {
			if strings.HasPrefix(trimmed, "- ") {
				val := strings.Trim(strings.TrimSpace(strings.TrimPrefix(trimmed, "- ")), `"'`)
				if val != "" {
					tags = append(tags, val)
				}
				continue
			}
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				continue
			}
			inTags = false
		}
		if k, v, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(k) == "tags" {
			val := strings.TrimSpace(v)
			if val == "" {
				inTags = true
				continue
			}
			if strings.HasPrefix(val, "[") && strings.HasSuffix(val, "]") {
				inner := strings.TrimSuffix(strings.TrimPrefix(val, "["), "]")
				for _, part := range strings.Split(inner, ",") {
					t := strings.Trim(strings.TrimSpace(part), `"'`)
					if t != "" {
						tags = append(tags, t)
					}
				}
			} else {
				t := strings.Trim(val, `"'`)
				if t != "" {
					tags = append(tags, t)
				}
			}
		}
	}
	return tags
}

func derivePackageTag(repoRoot, relPath string) (string, bool) {
	if strings.HasPrefix(relPath, "docs/") || strings.HasPrefix(relPath, ".tillr/") {
		return "", false
	}
	pkgDir := packageDirFromPath(relPath)
	if pkgDir == "" || pkgDir == "." {
		return "", false
	}

	if repoRoot != "" {
		if modDir, modName, ok := findGoModuleForDir(repoRoot, pkgDir); ok {
			sub := strings.TrimPrefix(pkgDir, modDir)
			sub = strings.TrimPrefix(sub, "/")
			if modDir == "." {
				sub = pkgDir
			}
			if sub == "" || sub == "." {
				return "pkg:" + modName, true
			}
			return "pkg:" + modName + "/" + sub, true
		}
	}

	// Zero-disk fallback using conventional repository layout.
	parts := strings.Split(pkgDir, "/")
	if parts[0] == "tools" && len(parts) >= 2 {
		mod := parts[1]
		if len(parts) == 2 {
			return "pkg:" + mod, true
		}
		return "pkg:" + mod + "/" + strings.Join(parts[2:], "/"), true
	}
	if len(parts) >= 2 {
		return "pkg:" + parts[0] + "/" + strings.Join(parts[1:], "/"), true
	}
	return "", false
}

func packageDirFromPath(relPath string) string {
	p := strings.TrimSuffix(relPath, "/")
	if p == "" {
		return ""
	}
	if strings.HasSuffix(relPath, "/") {
		return p
	}
	base := path.Base(p)
	if sourceExtRe.MatchString(base) {
		return path.Dir(p)
	}
	return p
}

func findGoModuleForDir(repoRoot, relDir string) (modDir, modName string, ok bool) {
	cur := relDir
	for {
		goModPath := filepath.Join(repoRoot, filepath.FromSlash(cur), "go.mod")
		if data, err := os.ReadFile(goModPath); err == nil {
			name := parseGoModuleBaseName(string(data))
			if name == "" && cur != "." {
				name = path.Base(cur)
			}
			if name != "" {
				return cur, name, true
			}
		}
		if cur == "." || cur == "" {
			break
		}
		next := path.Dir(cur)
		if next == cur {
			break
		}
		cur = next
	}
	return "", "", false
}

func parseGoModuleBaseName(goMod string) string {
	for _, line := range strings.Split(strings.ReplaceAll(goMod, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "module ") {
			modPath := strings.TrimSpace(strings.TrimPrefix(trimmed, "module "))
			if idx := strings.IndexAny(modPath, " \t"); idx >= 0 {
				modPath = modPath[:idx]
			}
			return path.Base(modPath)
		}
	}
	return ""
}

func packageWatchPaths(pkgTag string) []string {
	rest := strings.TrimPrefix(pkgTag, "pkg:")
	if rest == "" {
		return nil
	}
	return []string{"tools/" + rest + "/", rest + "/"}
}

func isBuiltInDeterministicLeaf(nodeID string) bool {
	switch nodeID {
	case LeafBuildContract, LeafTreeAndPackages, LeafDocsIndex, LeafRulingsRoadmap, LeafIntakeRules, LeafOpenDefects:
		return true
	default:
		return false
	}
}

func hashParams(params map[string]string) string {
	if len(params) == 0 {
		return ""
	}
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(params[k])
		b.WriteByte('\n')
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:8])
}
