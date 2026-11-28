package pathclaims

import (
	"os/exec"
	"slices"
	"strings"
	"sync"

	"github.com/mschulkind-oss/tillr/packmirror"

	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
)

// Holder is the item that holds a path. Live is true for an item with a run or
// landing in progress; a non-live holder blocks only items later in queue order,
// so two idle candidates on one file cannot hold each other.
type Holder struct {
	Item  string
	Live  bool
	Order int
}

// Live maps a normalized repository path to the item holding it.
type Live map[string]Holder

var (
	diffMu    sync.Mutex
	diffCache = map[string][]string{}
)

// CandidatePaths answers the files an item holds: the committed diff base..head
// plus the non-mirror conflict paths, without shared build outputs, expanded by
// the 1-to-1 pack-mirror companions. A diff that cannot be read claims nothing.
func CandidatePaths(root, base, head string, conflictReports []string) []string {
	var paths []string
	if base != "" && head != "" {
		paths = diff(root, base, head)
	}
	if len(conflictReports) > 0 {
		filtered, _ := boundary.FilterMirrorConflictReports(conflictReports, runhistory.ConflictPath)
		paths = append(paths, runhistory.ConflictPaths(filtered)...)
	}
	kept := paths[:0:0]
	for _, p := range paths {
		if !sharedOutput(p) {
			kept = append(kept, p)
		}
	}
	return boundary.ClaimCompanionPaths(dedupe(kept))
}

func diff(root, base, head string) []string {
	key := root + "\x00" + base + "\x00" + head
	diffMu.Lock()
	cached, ok := diffCache[key]
	diffMu.Unlock()
	if ok {
		return cached
	}
	out, err := exec.Command("git", "-C", root, "diff-tree", "-r", "--no-commit-id", "--name-only", "--no-renames", "-z", base, head, "--").Output()
	if err != nil {
		return nil // not cached: the objects may arrive later
	}
	var paths []string
	for _, p := range strings.Split(string(out), "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	diffMu.Lock()
	diffCache[key] = paths
	diffMu.Unlock()
	return paths
}

// sharedOutput reports whether a path is a cross-module build artifact that
// unrelated items regenerate: the support revision stamp and the web build output.
func sharedOutput(p string) bool {
	return p == packmirror.SupportRevisionRelPath || strings.HasSuffix(p, "/support-revision") ||
		packmirror.IsGeneratedWebDistPath(p) || strings.Contains(p, "/web/dist/") ||
		strings.HasSuffix(p, "/web/dist-source-digest")
}

func dedupe(paths []string) []string {
	var out []string
	for _, p := range paths {
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// Add records each path as held by h, replacing a holder that does not outrank it.
func (l Live) Add(h Holder, paths []string) {
	for _, p := range paths {
		if cur, ok := l[p]; !ok || cur.Item == h.Item || (!cur.Live && h.Live) {
			l[p] = h
		}
	}
}

// Contended answers the holder blocking item (at queue position order) and the
// overlapping paths. A live holder blocks anyone; an idle one blocks later items.
func (l Live) Contended(item string, order int, paths []string) (string, []string) {
	holder := ""
	var contended []string
	for _, p := range paths {
		h, ok := l[p]
		if !ok || h.Item == item || !(h.Live || h.Order < order) {
			continue
		}
		if holder == "" {
			holder = h.Item
		}
		contended = append(contended, p)
	}
	return holder, contended
}
