package trunkland

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-drain/internal/docintake"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	// TrunkFixerRank places a fixer at the head of the queue: the trunk is red for every
	// other item, so a fixer that waited behind ordinary work would hold the whole queue.
	TrunkFixerRank = "000"
	// TrunkFixerSeat is the role a fixer asks for. A fixer is implementation work.
	TrunkFixerSeat = item.SeatBuild
	// RefusalTrunkAlreadyRed is the `drain.refusal` step a base replay writes when it
	// reproduces the gate's failure on the base. It is a refusal about the trunk, not a
	// verdict about the candidate.
	RefusalTrunkAlreadyRed = "trunk-already-red"
	// TrunkFixerIDLength is how many hex characters of the red sha the item id carries:
	// long enough to be unique in practice, short enough to read.
	TrunkFixerIDLength = 12
)

// Rolling cadence. The criteria fix these, so they are constants rather than a policy key:
// a rolling run every RollingEveryLandings landings, every RollingEvery of wall clock, and
// once before the queue drains.
const (
	RollingEveryLandings = 8
	RollingEvery         = 20 * time.Minute
)

// TrunkFixerID answers the item id for one red sha: `fixer-main-<red_sha12>`.
func TrunkFixerID(sha string) string {
	sha = strings.TrimSpace(sha)
	if len(sha) > TrunkFixerIDLength {
		sha = sha[:TrunkFixerIDLength]
	}
	return drainmodel.TrunkFixerPrefix + strings.ToLower(sha)
}

// TrunkFixerSHA answers the sha a fixer id names, or "" when it names none.
func TrunkFixerSHA(itemID string) string {
	if !drainmodel.IsTrunkFixer(itemID) {
		return ""
	}
	rest := strings.TrimPrefix(itemID, drainmodel.TrunkFixerPrefix)
	if sha, _, ok := strings.Cut(rest, "-"); ok && len(sha) >= TrunkFixerIDLength {
		return sha
	}
	return rest
}

// GateCode reports whether a repo-relative path is the gate's own code.
func GateCode(path string) bool {
	return GateCodeWith(path, GateCodePaths)
}

func GateCodeWith(path string, gatePaths []string) bool {
	path = filepath.ToSlash(strings.TrimSpace(path))
	for _, entry := range gatePaths {
		if path == strings.TrimSuffix(entry, "/") || strings.HasPrefix(path, entry) {
			return true
		}
	}
	return false
}

// TrunkFixerFence answers the fixer's fence: the union of the suspect paths and the
// failing checks' watched paths, minus the gate's own code.
//
// The subtraction is what makes the recursion exemption real rather than decorative. A
// fixer may repair anything the red change or a failing check touches; it may not reach
// the program that decides whether it passed. A fence that ends up empty is a refusal to
// file at all, which the caller reports rather than filing a fixer that cannot work.
func TrunkFixerFence(suspect []string, watches []string) []string {
	fence, _ := TrunkFixerPathsWithGate(suspect, watches, GateCodePaths)
	return fence
}

// TrunkFixerFenceWithGate answers TrunkFixerFence using the given gate-protected paths.
func TrunkFixerFenceWithGate(suspect, watches, gatePaths []string) []string {
	fence, _ := TrunkFixerPathsWithGate(suspect, watches, gatePaths)
	return fence
}

// TrunkFixerPaths also names paths that cannot belong to a repository-relative fence.
// Reject traversal components rather than cleaning them into a different permission.
func TrunkFixerPaths(suspect []string, watches []string) ([]string, []string) {
	return TrunkFixerPathsWithGate(suspect, watches, GateCodePaths)
}

func TrunkFixerPathsWithGate(suspect, watches, gatePaths []string) ([]string, []string) {
	all := append(append([]string{}, suspect...), watches...)
	seen := map[string]bool{}
	fence, dropped := []string{}, []string{}
	for _, path := range all {
		path = filepath.ToSlash(strings.TrimSpace(path))
		if path == "" || seen[path] {
			continue
		}
		seen[path] = true
		unsafe := filepath.IsAbs(path) || path == "." || strings.HasPrefix(path, "./")
		for _, part := range strings.Split(path, "/") {
			unsafe = unsafe || part == ".."
		}
		if unsafe {
			dropped = append(dropped, path)
		} else if !GateCodeWith(filepath.ToSlash(filepath.Clean(path)), gatePaths) {
			// A broad directory must not grant indirect permission to edit the gate.
			containsGate := false
			for _, gate := range gatePaths {
				containsGate = containsGate || strings.HasPrefix(gate, filepath.ToSlash(filepath.Clean(path))+"/")
			}
			if containsGate {
				dropped = append(dropped, path)
			} else {
				fence = append(fence, path)
			}
		}
	}
	sort.Strings(fence)
	sort.Strings(dropped)
	return fence, dropped
}

// CheckWatches answers the paths a set of failing checks watches: every read and write
// path the gate's plan declared for them, in check-id order so the fixture fence is
// stable. A check whose watch set the plan did not carry contributes nothing.
func CheckWatches(watches map[string][]string, checks []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0)
	ids := append([]string{}, checks...)
	sort.Strings(ids)
	for _, id := range ids {
		for _, path := range watches[id] {
			path = filepath.ToSlash(strings.TrimSpace(path))
			if path == "" || seen[path] {
				continue
			}
			seen[path] = true
			out = append(out, path)
		}
	}
	return out
}

// JoinCheckLogs keeps the tip's reference when both replays logged a check.
func JoinCheckLogs(base, tip map[string]string) map[string]string {
	if len(tip) == 0 {
		return base
	}
	logs := make(map[string]string, len(base)+len(tip))
	for id, ref := range base {
		logs[id] = ref
	}
	for id, ref := range tip {
		logs[id] = ref
	}
	return logs
}

// allIn answers whether every one of want is in have.
func AllIn(want, have []string) bool {
	set := map[string]bool{}
	for _, check := range have {
		set[check] = true
	}
	for _, check := range want {
		if !set[check] {
			return false
		}
	}
	return true
}

// OpenTrunkRedNotice returns a brief notice naming any open trunk fixers and their
// failing checks when staging a non-fixer run while the trunk is red (OQ-GP7).
// Opened read-only, never under the store write lock.
func OpenTrunkRedNotice(ctx context.Context, storePath string) (string, error) {
	r, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return "", err
	}
	defer r.Close()
	var lines []string
	err = r.ReadTx(ctx, func(reader *store.Reader) error {
		declared, err := definition.ForReader(reader)
		if err != nil {
			return err
		}
		rows, err := reader.Query(`SELECT i.item_id, i.state, COALESCE(c.text, '') FROM items i LEFT JOIN item_criteria c ON i.item_id = c.item_id AND c.criterion_id = 'trunk-green' WHERE i.item_id LIKE 'fixer-main-%' ORDER BY i.item_id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, state, text string
			if err := rows.Scan(&id, &state, &text); err != nil {
				return err
			}
			if docintake.FinishedState(declared.Parsed, state) {
				continue
			}
			checks := fixer.FixerChecks(text)
			checkText := "unknown check"
			if len(checks) > 0 {
				checkText = strings.Join(checks, ", ")
			}
			lines = append(lines, fmt.Sprintf("- Trunk check red on %s; remedy fixer: %s. Do not spend your run on this pre-existing trunk failure.", checkText, id))
		}
		return rows.Err()
	})
	if err != nil || len(lines) == 0 {
		return "", err
	}
	return "Trunk state notice (pre-existing red check; not caused by this item):\n" + strings.Join(lines, "\n"), nil
}

// PreferReplayCheckLogs returns a copy of base with every non-empty replay log
// overriding the candidate's log for the same check id, so a trunk fixer carries
// what the base or tip replay saw rather than the candidate's own gate output.
func PreferReplayCheckLogs(base, replay map[string]string) map[string]string {
	if len(replay) == 0 {
		return base
	}
	out := make(map[string]string, len(base)+len(replay))
	for id, ref := range base {
		out[id] = ref
	}
	for id, ref := range replay {
		if ref != "" {
			out[id] = ref
		}
	}
	return out
}

// IntersectingRedPaths returns the sorted unique candidate paths that intersect any red
// check's declared reads. Go test selectors without an exact entry use their module
// scope, not the broader reads of the suite. Other undeclared reads default to ["."].
func IntersectingRedPaths(redChecks []string, checkReads map[string][]string, changedPaths []string) []string {
	if len(changedPaths) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, checkID := range redChecks {
		reads := EffectiveReads(checkID, checkReads)
		if len(reads) == 0 {
			// Undeclared reads default to ["."] (whole-tree), matching checkfiles.go.
			reads = []string{"."}
		}
		for _, path := range changedPaths {
			if seen[path] {
				continue
			}
			if ReadsCoverPath(reads, path) {
				seen[path] = true
				out = append(out, path)
			}
		}
	}
	sort.Strings(out)
	return out
}

// EffectiveReads returns the paths a red check reads: its declared reads, else the module
// scope of a go-test selector, else nil (undeclared, which callers judge as whole-tree).
func EffectiveReads(checkID string, checkReads map[string][]string) []string {
	reads, declared := checkReads[checkID]
	if declared {
		return reads
	}
	if selector, ok := strings.CutPrefix(checkID, "go-test:"); ok {
		module, _, hasScope := strings.Cut(selector, ":")
		if hasScope && filepath.IsLocal(module) && filepath.Clean(module) != "." {
			return []string{module}
		}
	}
	return nil
}

func ReadsCoverPath(reads []string, path string) bool {
	return fixer.ReadsCoverPath(reads, path)
}

func ContainsString(list []string, want string) bool {
	for _, have := range list {
		if have == want {
			return true
		}
	}
	return false
}

// FixerFenceWidenedKind records the paths a trunk fixer's fence grew by because its worker
// named them in a fence obstacle.
const FixerFenceWidenedKind = "drain.fixer-fence-widened"

func init() {
	if err := event.Register(FixerFenceWidenedKind, drainmodel.Utility); err != nil {
		panic(err)
	}
}

// GateCodePaths is the gate's own code. A fixer's fence is the union of the suspect
// change and the failing checks' watched paths, with these removed: a fixer that could
// edit the gate could make the red disappear by weakening the judge, which is the one
// repair that must never be available to it. The entries are repo-relative prefixes.
var GateCodePaths = []string{
	".tillr.toml",
	"tools/tillr-gate/",
	"tools/gate/",
	"tools/tillr-loop/",
	"tools/tillr-drain/drain/fixer_gate.go",
	"tools/gate-timing-declarations.json",
	"yolo-packs/tillr/files/local/share/tillr/tillr-gate/",
	"yolo-packs/tillr/files/local/share/tillr/tillr-loop/",
	"yolo-packs/tillr/files/local/share/tillr/tillr-drain/drain/fixer_gate.go",
}
