package pathclaims

import (
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
)

// mdFile answers the cleaned repository-relative Markdown file a reference names
// (the part before any '#'), or "" when it names none: empty, absolute, outside the
// repository, a directory, a glob or not a .md file.
func mdFile(ref string) string {
	file, _, _ := strings.Cut(ref, "#")
	clean := path.Clean(file)
	if file == "" || strings.ContainsAny(file, "\\*?[") || strings.HasSuffix(file, "/") || path.IsAbs(file) ||
		clean == ".." || strings.HasPrefix(clean, "../") || !strings.HasSuffix(clean, ".md") {
		return ""
	}
	return clean
}

func addUnique(paths []string, p string) []string {
	if p == "" {
		return paths
	}
	for _, have := range paths {
		if have == p {
			return paths
		}
	}
	return append(paths, p)
}

// ConflictDocPaths is Source 2: the Markdown files a conflict-design run may write —
// the file part of the conflict's body reference, the item's design document, and each
// of docMatches (the docs/**/*.md paths its text names) that is a file under root.
// A path the text names that is not in the tree claims nothing.
func ConflictDocPaths(root, bodyRef, designDoc string, docMatches []string) []string {
	var paths []string
	paths = addUnique(paths, mdFile(bodyRef))
	paths = addUnique(paths, mdFile(designDoc))
	for _, m := range docMatches {
		file := mdFile(m)
		if file == "" {
			continue
		}
		if fi, err := os.Stat(filepath.Join(root, filepath.FromSlash(file))); err == nil && fi.Mode().IsRegular() {
			paths = addUnique(paths, file)
		}
	}
	return paths
}

// StaticDoc is what an item declares about the Markdown files its dispatch edits.
type StaticDoc struct {
	// Seat is the dispatched stage's seat, or the item's seat outside a workflow.
	Seat string
	// DocumentIntake marks a comment item or a mirrored item-design-* item, whose
	// design document is its edit target whatever its seat.
	DocumentIntake bool
	// MirroredDesign marks an item-design-* item, which also owns its companion plan.
	MirroredDesign bool
	DesignDoc      string
	BodyRef        string
	Allowed        []string
}

// StaticDocPaths is Source 3: the exact Markdown files a document-intake or
// design/docs dispatch edits, known from the item alone. A build dispatch claims
// none of them, so code tasks sharing one companion plan or design document run
// in parallel.
func StaticDocPaths(d StaticDoc) []string {
	docSeat := d.Seat == "design" || d.Seat == "docs"
	var paths []string
	if docSeat || d.DocumentIntake {
		doc := mdFile(d.DesignDoc)
		paths = addUnique(paths, doc)
		if doc != "" && d.MirroredDesign && !strings.HasSuffix(doc, "-plan.md") {
			paths = addUnique(paths, strings.TrimSuffix(doc, ".md")+"-plan.md")
		}
	}
	if docSeat {
		paths = addUnique(paths, mdFile(d.BodyRef))
		for _, a := range d.Allowed {
			paths = addUnique(paths, mdFile(a))
		}
	}
	return paths
}

// Union answers a and b joined, a first, without repeats.
func Union(a, b []string) []string {
	out := append([]string(nil), a...)
	for _, p := range b {
		out = addUnique(out, p)
	}
	return out
}

// SplitPartPaths returns the exact-file static claims (Source 3) for a split part's
// Paths union SharedFiles, expanded via ClaimCompanionPaths. When the union is empty
// or any entry fails NormalizeWritePaths (directory, glob, .., or outside root), it
// returns nil so the part falls back to classify.
func SplitPartPaths(root string, paths, sharedFiles []string) []string {
	raw := Union(paths, sharedFiles)
	if len(raw) == 0 {
		return nil
	}
	normalized, err := boundary.NormalizeWritePaths(root, raw)
	if err != nil || len(normalized) == 0 {
		return nil
	}
	return boundary.ClaimCompanionPaths(normalized)
}
