package stager

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-item/item"
)

// designLineage answers the depends-on design lineage of an item: every governing document
// reached by a breadth-first walk from the seed documents along depends-on edges. Each edge
// comes from two places: the store's projected document_dependencies rows (storeDeps) and the
// `depends-on` entries of the visited document's YAML frontmatter, read from under root. A
// visited document is never walked twice, so a cycle ends. A target keeps its nested docs/
// prefix, a relative target resolves against the visited document's directory, a #fragment is
// dropped, and a target outside a docs/ path is refused by conflictDocPath. A document the
// frontmatter names but the tree does not hold is skipped, not an error. The order is
// deterministic: seeds in the given order, then each document's edges in their recorded order.
func designLineage(root string, seeds []string, storeDeps []item.DocumentDependency) []string {
	byDependent := map[string][]string{}
	for _, d := range storeDeps {
		dependent := conflictDocPath(d.DependentDoc, "")
		if dependent == "" {
			continue
		}
		byDependent[dependent] = append(byDependent[dependent], d.DependencyDoc)
	}
	var queue []string
	for _, seed := range seeds {
		if doc := lineageDocPath(seed, ""); doc != "" {
			queue = append(queue, doc)
		}
	}
	seen := map[string]bool{}
	var out []string
	for len(queue) > 0 {
		doc := queue[0]
		queue = queue[1:]
		if seen[doc] {
			continue
		}
		seen[doc] = true
		out = append(out, doc)
		targets := append([]string(nil), byDependent[doc]...)
		if content, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(doc))); err == nil {
			targets = append(targets, frontmatterDependsOn(content)...)
		}
		for _, raw := range targets {
			if next := lineageDocPath(raw, doc); next != "" && !seen[next] {
				queue = append(queue, next)
			}
		}
	}
	return out
}

// lineageDocPath normalizes one depends-on target, dropping any #fragment, against the
// visited document bodyFile. It returns "" for a target that is not a clean docs/ path.
func lineageDocPath(raw, bodyFile string) string {
	file, _, _ := strings.Cut(strings.TrimSpace(raw), "#")
	return conflictDocPath(file, bodyFile)
}

// frontmatterDependsOn answers the `depends-on` values of a Markdown document's YAML
// frontmatter: a block list, an inline list, or a scalar. A document without frontmatter, or
// without the key, has none.
func frontmatterDependsOn(content []byte) []string {
	lines := strings.Split(strings.ReplaceAll(string(content), "\r\n", "\n"), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return nil
	}
	unquote := func(s string) string {
		s = strings.TrimSpace(s)
		if len(s) >= 2 && (s[0] == '"' || s[0] == '\'') && s[len(s)-1] == s[0] {
			s = s[1 : len(s)-1]
		}
		return s
	}
	const key = "depends-on:"
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			return nil
		}
		if !strings.HasPrefix(lines[i], key) {
			continue
		}
		var values []string
		rest := strings.TrimSpace(strings.TrimPrefix(lines[i], key))
		if rest != "" {
			rest = strings.TrimSuffix(strings.TrimPrefix(rest, "["), "]")
			for _, v := range strings.Split(rest, ",") {
				if v = unquote(v); v != "" {
					values = append(values, v)
				}
			}
			return values
		}
		for j := i + 1; j < len(lines); j++ {
			t := strings.TrimSpace(lines[j])
			if strings.HasPrefix(t, "- ") {
				if v := unquote(strings.TrimPrefix(t, "- ")); v != "" {
					values = append(values, v)
				}
				continue
			}
			if t == "" || t == "---" || !strings.HasPrefix(lines[j], " ") {
				break
			}
		}
		return values
	}
	return nil
}
