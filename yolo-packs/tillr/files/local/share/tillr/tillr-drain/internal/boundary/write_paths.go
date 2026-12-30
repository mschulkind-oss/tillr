package boundary

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr/packmirror"
	"github.com/mschulkind-oss/tillr/settings"
)

const workflowsSourceRoot = "config/tillr/workflows/"

// NormalizeWritePaths returns the repository-relative file paths in stable,
// first-seen, deduplicated order. It refuses an empty string, ".", "..", a leading or
// trailing slash, parent traversal, a glob metacharacter (*, ?, [) unless it names an
// existing non-directory file under root, and a path that names an existing directory
// under root.
func NormalizeWritePaths(root string, paths []string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, raw := range paths {
		switch {
		case raw == "":
			return nil, fmt.Errorf("write path is empty")
		case raw == "." || raw == "..":
			return nil, fmt.Errorf("write path %q is not a file", raw)
		case strings.HasPrefix(raw, "/") || strings.HasSuffix(raw, "/"):
			return nil, fmt.Errorf("write path %q has a leading or trailing slash", raw)
		}
		for _, part := range strings.Split(filepath.ToSlash(raw), "/") {
			if part == ".." {
				return nil, fmt.Errorf("write path %q traverses to a parent", raw)
			}
		}
		p := filepath.ToSlash(filepath.Clean(raw))
		if p == "." || p == ".." || strings.HasPrefix(p, "../") || strings.HasPrefix(p, "/") {
			return nil, fmt.Errorf("write path %q is not a repository file", raw)
		}
		var fi os.FileInfo
		var statErr error
		if root != "" {
			fi, statErr = os.Stat(filepath.Join(root, filepath.FromSlash(p)))
			if statErr == nil && fi.IsDir() {
				return nil, fmt.Errorf("write path %q is a directory", raw)
			}
		}
		if strings.ContainsAny(raw, "*?[") && (root == "" || statErr != nil) {
			return nil, fmt.Errorf("write path %q holds a glob metacharacter", raw)
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out, nil
}

// PrincipleZeroRoadmaps returns the roadmaps configured under [sync] roadmaps, as a
// defensive copy. It returns nil for an empty root, failed or absent settings, or an
// empty configured list: a repository without configured roadmaps has none to write.
func PrincipleZeroRoadmaps(root string) []string {
	if root == "" {
		return nil
	}
	cfg, err := settings.Read(root)
	if err != nil || len(cfg.Sync.Roadmaps) == 0 {
		return nil
	}
	return append([]string(nil), cfg.Sync.Roadmaps...)
}

// PrincipleZeroWritePaths widens a promoted design run beyond the classifier's
// implementation claim. The design and plan live under docs/design/ and any
// configured roadmap must be writable too. Ordinary build deliveries are not
// widened by this helper.

func PrincipleZeroWritePaths(paths, roadmaps []string) []string {
	out := make([]string, 0, len(paths)+len(roadmaps)+1)
	seen := map[string]bool{}
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" || p == ".." || strings.HasPrefix(p, "/") {
			return
		}
		dir := strings.HasSuffix(p, "/")
		p = filepath.ToSlash(filepath.Clean(p))
		if p == ".." || strings.HasPrefix(p, "../") || strings.HasPrefix(p, "/") {
			return
		}
		if dir && p != "." {
			p += "/"
		}
		if p == "." || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	for _, p := range paths {
		add(p)
	}
	add("docs/design/")
	for _, p := range roadmaps {
		add(p)
	}
	return out
}

// ClaimCompanionPaths returns paths plus the 1-to-1 pack-mirror companion of each
// path, in either direction, deduplicated and in stable order. It never adds a
// companion for the support revision stamp, the web build output, SKILL.md,
// tillrdocs/ or a module README.md; such a path is claimed only when the input names it.
func ClaimCompanionPaths(paths []string) []string {
	out := make([]string, 0, len(paths))
	seen := map[string]bool{}
	add := func(p string) {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, p := range paths {
		add(p)
		if c, ok := companionPath(p); ok {
			add(c)
		}
	}
	return out
}

func companionPath(p string) (string, bool) {
	if p == packmirror.SupportRevisionRelPath || p == packmirror.SupportArchiveRelPath {
		return "", false
	}
	if rel, ok := strings.CutPrefix(p, workflowsSourceRoot); ok {
		if mirroredRel(rel) {
			return TillrMirrorRoot + packmirror.WorkflowsMount + "/" + rel, true
		}
		return "", false
	}
	if rest, ok := strings.CutPrefix(p, "tools/"); ok {
		module, rel, ok := strings.Cut(rest, "/")
		if ok && mirroredModule(module) && mirroredRel(rel) {
			return TillrMirrorRoot + module + "/" + rel, true
		}
		return "", false
	}
	if rest, ok := strings.CutPrefix(p, TillrMirrorRoot); ok {
		module, rel, ok := strings.Cut(rest, "/")
		if !ok || !mirroredRel(rel) {
			return "", false
		}
		if module == packmirror.WorkflowsMount {
			return workflowsSourceRoot + rel, true
		}
		if mirroredModule(module) {
			return "tools/" + module + "/" + rel, true
		}
	}
	return "", false
}

func mirroredModule(module string) bool {
	if module == packmirror.LoopModule {
		return true
	}
	for _, shipped := range packmirror.Shipped {
		if module == shipped {
			return true
		}
	}
	return false
}

// mirroredRel reports whether a module-relative path is a plain mirrored file, not
// derived output or a document the pack owns separately.
func mirroredRel(rel string) bool {
	switch {
	case rel == "" || rel == "README.md" || rel == "SKILL.md" || strings.HasSuffix(rel, "/SKILL.md"):
		return false
	case rel == "buildstamp/support-revision" || strings.HasSuffix(rel, "/support-revision"):
		return false
	case packmirror.IsGeneratedWebDistPath(rel):
		return false
	case strings.HasPrefix(rel, "tillrdocs/"):
		return false
	}
	return true
}
