package pathclaims

import (
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
)

// Declared is what a writing dispatch states about the files it will edit before it runs
// (Source 4): the delivery classifier's write_paths and the dispatched node's own scope.
type Declared struct {
	// Kind is the recorded delivery kind; ForkActive is true while a fork piece of a
	// both delivery has not landed, so the repository half is not yet the dispatch.
	Kind       string
	ForkActive bool
	WritePaths []string
	// NodeScope is the stage's explicit write_scope (nil when it inherits the fence).
	NodeScope []string
}

// DeclaredPaths answers the exact files a writing dispatch claims, expanded by the
// 1-to-1 pack-mirror companions. An explicit node scope claims its exact files and
// nothing else (a directory or glob entry claims none); otherwise a repo delivery, or
// the repository half of a both delivery, claims its write_paths. Anything the
// declaration gets wrong claims nothing: an undeclared edit is never refused here.
func DeclaredPaths(root string, d Declared) []string {
	var paths []string
	switch {
	case d.NodeScope != nil:
		for _, p := range d.NodeScope {
			if strings.HasSuffix(p, "/") {
				continue
			}
			if one, err := boundary.NormalizeWritePaths(root, []string{p}); err == nil {
				paths = append(paths, one...)
			}
		}
	case d.Kind == "repo" || (d.Kind == "both" && !d.ForkActive):
		paths, _ = boundary.NormalizeWritePaths(root, d.WritePaths)
	}
	if len(paths) == 0 {
		return nil
	}
	return boundary.ClaimCompanionPaths(paths)
}
