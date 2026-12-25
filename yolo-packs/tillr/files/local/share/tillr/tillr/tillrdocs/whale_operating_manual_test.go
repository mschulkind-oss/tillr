package tillrdocs

import (
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const whaleManualPath = "docs/reference/whale-operating-manual.md"

var (
	whaleMarkdownDestination = regexp.MustCompile(`(?:\!?\[[^\]\n]*\]\(\s*|(?m:^\s{0,3}\[[^\]\n]+\]:[ \t]*))<?([^>\s)]+)>?`)
	whaleRepoPath            = regexp.MustCompile("`((?:[.]{1,2}/)?(?:[\\w.-]+/)+[\\w.-]+/?)`")
	whaleRetiredPolicy       = regexp.MustCompile(`(?i)authoritative[[:space:]]+heavy[[:space:]]+proof|red[[:space:]]+trunk[[:space:]]+pauses[[:space:]]+ordinary|\btrunk-broken\b|fast-forward[[:space:]]+or[[:space:]]+rebase[[:space:]]+cleanly`)
	whaleSQLTable            = regexp.MustCompile(`(?i)\b(?:FROM|JOIN)[[:space:]]+([a-z_][a-z_0-9]*)\b`)
)

func TestWhaleOperatingManualFreshness(t *testing.T) {
	root := repoRootForTest(t)
	read := func(path string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	manual, guide := read(whaleManualPath), read("AGENTS.md")
	linked := false
	for _, path := range whaleRelativeLinkPaths(guide) {
		if filepath.Clean(path) == whaleManualPath {
			linked = true
		}
	}
	if !linked {
		t.Errorf("AGENTS.md must link to %s", whaleManualPath)
	}
	for _, path := range whaleRelativeLinkPaths(manual) {
		if _, err := os.Stat(filepath.Join(root, filepath.Dir(whaleManualPath), path)); err != nil {
			t.Errorf("manual link %q: %v", path, err)
		}
	}
	for _, match := range whaleRepoPath.FindAllStringSubmatch(manual, -1) {
		path := match[1]
		base := root
		if strings.HasPrefix(path, "./") || strings.HasPrefix(path, "../") {
			base = filepath.Join(root, filepath.Dir(whaleManualPath))
		}
		if _, err := os.Stat(filepath.Join(base, path)); err != nil {
			t.Errorf("manual repository path %q: %v", path, err)
		}
	}
	checkRetiredPolicy := func(path, text string) {
		if match := whaleRetiredPolicy.FindString(text); match != "" {
			t.Errorf("%s contains retired policy wording %q", path, match)
		}
	}
	checkRetiredPolicy(whaleManualPath, manual)
	checkRetiredPolicy("AGENTS.md", guide)
	whaleSkillDir := "yolo-packs/tillr/skills/whale"
	skillDocs, err := filepath.Glob(filepath.Join(root, whaleSkillDir, "*.md"))
	if err != nil || len(skillDocs) == 0 {
		t.Fatalf("finding whale skill Markdown: %d files, error: %v", len(skillDocs), err)
	}
	for _, path := range skillDocs {
		rel := filepath.Join(whaleSkillDir, filepath.Base(path))
		checkRetiredPolicy(rel, read(rel))
	}

	schema := map[string]string{
		"queue_disposition": "tools/tillr-drain/schema/ddl/ddl.go",
		"holds":             "tools/tillr-item/schema/schema.go",
		"telemetry_samples": "tools/tillr-drain/internal/telemetrydb/telemetrydb.go",
	}
	queried := make(map[string]bool)
	for i, fence := range strings.Split(manual, "```") {
		// Odd parts are code fences; restrict SQL extraction to query commands, not prose.
		if i%2 == 0 || !strings.HasPrefix(fence, "bash\n") || !strings.Contains(fence, "sqlite3 ") {
			continue
		}
		for _, match := range whaleSQLTable.FindAllStringSubmatch(fence, -1) {
			table := strings.ToLower(match[1])
			if _, ok := schema[table]; !ok {
				t.Errorf("manual SQL table %q has no production schema check", table)
			}
			queried[table] = true
		}
	}
	for table, path := range schema {
		if !queried[table] {
			t.Errorf("manual has no query for %s", table)
		}
		create := regexp.MustCompile(`(?i)\bCREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?` + table + `\s*\(`)
		if !create.MatchString(read(path)) {
			t.Errorf("%s no longer defines SQL table %s", path, table)
		}
	}
}

func whaleRelativeLinkPaths(text string) []string {
	var paths []string
	for _, match := range whaleMarkdownDestination.FindAllStringSubmatch(text, -1) {
		target, err := url.Parse(match[1])
		if err != nil {
			paths = append(paths, match[1]) // Fail closed on malformed relative links.
			continue
		}
		if !target.IsAbs() && target.Host == "" && target.Path != "" && !strings.HasPrefix(target.Path, "/") {
			paths = append(paths, target.Path)
		}
	}
	return paths
}
