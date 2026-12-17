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

const diffCacheMaxEntries = 4096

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

// TrunkOverlaps reports whether base..trunk modified any of paths (an exact-path
// match). Paths are a candidate's CandidatePaths, which already leave out the shared
// build outputs; a trunk diff that cannot be read reports no overlap.
func TrunkOverlaps(root, base, trunk string, paths []string) bool {
	if base == "" || trunk == "" || len(paths) == 0 {
		return false
	}
	for _, p := range diff(root, base, trunk) {
		if slices.Contains(paths, p) {
			return true
		}
	}
	return false
}

// DiffPaths returns the repository-relative paths changed between base and head.
func DiffPaths(root, base, head string) []string {
	if base == "" || head == "" {
		return nil
	}
	return append([]string(nil), diff(root, base, head)...)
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
	if len(diffCache) >= diffCacheMaxEntries {
		clear(diffCache)
	}
	diffCache[key] = paths
	diffMu.Unlock()
	return paths
}

// sharedOutput reports whether a path is a cross-module build artifact that
// unrelated items regenerate: the support revision stamp and the web build output.
func sharedOutput(p string) bool {
	return p == packmirror.SupportRevisionRelPath || strings.HasSuffix(p, "/support-revision") ||
		p == packmirror.SupportArchiveRelPath || strings.HasSuffix(p, "/support.tar.gz") ||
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

// outranks reports whether a outranks b: a live holder precedes an idle one, and
// among equals the smaller queue position wins.
func outranks(a, b Holder) bool {
	if a.Live != b.Live {
		return a.Live
	}
	return a.Order < b.Order
}

// Add records each path as held by h, replacing a holder that h outranks.
func (l Live) Add(h Holder, paths []string) {
	for _, p := range paths {
		if cur, ok := l[p]; !ok || cur.Item == h.Item || outranks(h, cur) {
			l[p] = h
		}
	}
}

// Contended answers the highest-precedence holder blocking item (at queue position
// order) and only the overlapping paths that holder holds. A live holder blocks
// anyone; an idle one blocks later items.
func (l Live) Contended(item string, order int, paths []string) (string, []string) {
	var best Holder
	found := false
	for _, p := range paths {
		h, ok := l[p]
		if !ok || h.Item == item || !(h.Live || h.Order < order) {
			continue
		}
		if !found || outranks(h, best) {
			best, found = h, true
		}
	}
	if !found {
		return "", nil
	}
	var contended []string
	for _, p := range paths {
		if h, ok := l[p]; ok && h.Item == best.Item {
			contended = append(contended, p)
		}
	}
	return best.Item, contended
}
