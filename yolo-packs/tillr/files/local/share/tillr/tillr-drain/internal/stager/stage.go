package stager

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/briefending"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/lanepool"
	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/workflow"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-item/requestmeta"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// The lane directory's layout, as the brief template's own comment fixes it and the adapters
// read it. Staging is the one writer of these names: an adapter resolves them relative to
// the brief, and `run exec` makes them reachable by running the adapter with its working
// directory at the worktree inside the lane directory.
const (
	// WorktreeDir is the named target: a git worktree of the drained repository, and the
	// adapter's working directory. A run's change lands here and nowhere else. The name is
	// run's, because a request's working_dir defaults to it and run derives the request.
	WorktreeDir = run.WorktreeDir
	// BriefFile is the rendered brief.
	BriefFile = "brief.md"
	// FenceFile is the run's fence, one repo-relative prefix per line.
	FenceFile = "fence.txt"
	// AccessFile records whether the staged run has "read_only" or "write" worktree access.
	AccessFile = run.AccessFile
	// BaseSHAFile is the sha the run was staged from, pinned before launch.
	BaseSHAFile = "base_sha"
	// ItemBaseSHAFile and ItemFenceFile retain the whole-item boundary while
	// base_sha and fence.txt describe the currently staged node.
	ItemBaseSHAFile = "item_base_sha"
	ItemFenceFile   = "item_fence.txt"
	// TargetFile is the worktree the run's change lands in when it is not the lane
	// worktree: a fork-series item's checkout under `.forks/lanes/<lane>/<fork>`. The
	// lane worktree is still created and is still the boundary target, but the candidate
	// is the fork checkout's HEAD and the gate runs there.
	TargetFile = "target"
	// PatchRefFile is the branch a fork-series item's delivery moves, refs/heads/patch/<fork>.
	// It is absent on an item that names no fork checkout.
	PatchRefFile = "patch_ref"
)

// The repo-owned companions a change to a tillr module is obliged to touch. They are named
// once, here, because a fence that omits one refuses the work after it is done: each is a
// file the module's own contract runs through, so a lane that could not write it would have
// to land a change the gate's documentation suite then fails.
const (
	// tillrSkillPath is the `tillr-operating` skill: the loop's home, and the document that
	// says what each module owns and when a face refuses.
	TillrSkillPath = "yolo-packs/tillr/skills/tillr-operating/SKILL.md"
	// tillrDocsTest is the suite that holds every module README to the Known Gaps callout
	// and runs every face a document names against the binary.
	TillrDocsTest = "tools/tillr/tillrdocs/"
	// museBackendTest is the suite for the adapters under `tools/tillr-run/backends/`.
	MuseBackendTest = "tests/tillr-muse-backend.test.py"
)

// fencePaths answers the fence a run is held to: the item's own allowed_paths, plus the
// repo-owned companions a change to that path is obliged to touch.
//
// # The pack copy of a tillr module
//
// `tools/tillr*` is delivered twice — as the source tree, and as the pack's copy under
// `yolo-packs/tillr/files/local/share/tillr/<module>/`, which `just pack-sync` rewrites from
// the source and the gate's `pack-sync` check compares. A fence that names the source and not
// the copy makes every compliant change a `boundary-scope-escape` before the gate ever runs.
//
// Measured 2026-11-14, and it cost an item: a brief that told the lane to run `just pack-sync`
// produced a candidate that `fenceViolation` refused on
// `yolo-packs/tillr/files/local/share/tillr/tillr-view/web/README.md`, so `item-obs-archive`
// was failed on a fence the brief itself had made mandatory.
//
// # The gate companions
//
// The mirrors are not the only derived entry, and deriving only them reproduces the same
// defect one layer out: a change to a tillr module is obliged to touch that module's README
// (the documentation suite checks it), the operating skill and the documentation suite
// itself, and nothing in an item's `allowed_paths` names them. So the fence derives them from
// the module the item did name:
//
//   - `tools/<module>/README.md` when the fence names a sub-path *inside* the module. A fence
//     that names the module's own directory already covers the README.
//   - `tillrSkillPath` and `tillrDocsTest` for every tillr module: both are the contract the
//     module's documentation is read under, and both are repo-owned.
//   - `tools/tillr-loop/` as a whole whenever the fence reaches `tillr-loop`. That module is a
//     program and its README and `test.py` sit beside it, so a fence naming
//     `tools/tillr-loop/tillr-loop` barred a lane from the two files the change is judged by.
//     The drain's embedded copy and its pack mirror also travel with an adapter change.
//   - `museBackendTest` for `tools/tillr-run/backends/`: the suite for exactly the path it
//     is derived from.
//
// The fence is derived here rather than declared per item because forgetting it is silent,
// and this is the one place staging, the planner, the escape check and a resume all read.
// Every consumer goes through this function or `fenceText`; none of them repeats a rule.
func FencePaths(allowed []string) []string {
	return workflow.FencePaths(allowed)
}

// fenceText is the fence as staging writes it to the lane's FenceFile: the derived fence
// (fencePaths), one repo-relative path per line, newline-terminated. Staging writes this
// text and the planner parses the same text with fenceEntries, so a plan and the escape
// check that convicts a run cannot disagree about where a lane may write.
func FenceText(allowed []string) string {
	paths := FencePaths(allowed)
	if len(paths) == 0 {
		return ""
	}
	return strings.Join(paths, "\n") + "\n"
}

// tillrModule answers the module a fence path names when it names a tillr tool's source tree:
// `tools/tillr-view/` is `tillr-view`, and `tools/tillr-drain/drain/plan.go` is `tillr-drain`.
// A path outside `tools/` names no module, and neither does a tool whose name is not one.
func TillrModule(p string) (string, bool) {
	rest, ok := strings.CutPrefix(p, "tools/")
	if !ok {
		return "", false
	}
	module, _, _ := strings.Cut(rest, "/")
	if !strings.HasPrefix(module, "tillr") {
		return "", false
	}
	return module, true
}

// OutOfFence is the fixed half of the brief's fence section: the state outside the fence
// that is never a run's to touch, whatever command it chose. It is stated in paths because a
// fence is paths, and the same list holds for every item, so it is not a per-item value.
//
// The one path outside the fence that is a run's own is stated separately from the denied
// list: a worker needs a clear, writable scratch exception rather than a path that looks
// forbidden. The path is the one `run exec` exports as YOLO_DURABLE_DIR, so it is a value and
// not a constant.
func OutOfFence(durableDir string) string {
	return "- the store, under the repository's .tillr directory;\n" +
		"- any other lane directory under the lane root;\n" +
		"- the main checkout, unless this brief names it as the target;\n" +
		"- git internals and refs other than the lane's own branch (including every patch/<fork> delivery branch);\n" +
		"- .forks/ outside the lane's own fork checkout;\n" +
		"- any edited or removed `tillr: item` directive comment. Only saved idea intake and document triage may add the declarations their task calls for.\n\n" +
		"Writable exception outside the target: your run's scratch directory, " + durableDir + ". It is not part of the repository change, and it is the only path outside the target worktree that this run may write."
}

// ConflictBrief is the conflict a conflict-fix run is asked to resolve: the paths git
// reported, the CONFLICT lines that named them, the three-way markers the merge produced,
// and the two commits the merge was between. The brief carries all four because a model
// that has only the paths has to repeat the merge to see what conflicts, and a model that
// has only the markers cannot tell which side of the merge is the candidate.
type ConflictBrief struct {
	Paths         []string
	Reports       []string
	Markers       string
	CandidateDiff string
	HeadSHA       string
	TrunkSHA      string
	OriginalRunID string
	// ResetToTrunk is true when a continued session's worktree was reset cleanly onto
	// TrunkSHA rather than keeping the candidate branch (footer warm-session repair).
	ResetToTrunk bool
	// PreparedHead is the pinned head when the loop retired the candidate's item block on
	// top of HeadSHA. The brief tells the worker not to re-apply that loop-owned commit.
	PreparedHead string
	// MirrorOmitted is true when conflicting pack-mirror copies under
	// yolo-packs/tillr/files/local/share/tillr/ were omitted because pack-sync regenerates
	// them after the repair.
	MirrorOmitted bool
}

// checkRunID refuses a run id that cannot name a run's record directory, before anything is
// staged. The run id staging keys the per-run copy on is the id the store records for the run
// (`runs.run_id`, written by `run exec` from the same request), never a stamp taken here: a
// second clock in staging would file one run's brief under a name no run record carries. Since
// it is also a path component, an empty id or one that walks out of <root>/.tillr/loop is
// refused rather than written to.
func CheckRunID(runID string) error {
	if runID == "" {
		return drainmodel.Usagef("staging needs a run id: it names the directory the run's brief, fence and base sha are kept in")
	}
	if runID == "." || runID == ".." || strings.ContainsAny(runID, `/\`) {
		return drainmodel.Usagef("the run id %q cannot name a directory: a run's records live at <root>/.tillr/loop/<run-id>", runID)
	}
	return nil
}

// isUnsafePathSegment reports whether id cannot safely name a single directory
// entry under a lane or item root.
func IsUnsafePathSegment(id string) bool {
	if id == "" || id == "." || id == ".." || strings.HasPrefix(id, ".") {
		return true
	}
	if strings.ContainsAny(id, "/\\\x00") {
		return true
	}
	return filepath.Clean(id) != id || filepath.Base(id) != id
}

// checkItemID refuses an item id that is not safe as a single path segment or
// that has the shape of a pool or desk lane name, before staging builds any
// path from it.
func CheckItemID(itemID string) error {
	if IsUnsafePathSegment(itemID) {
		return drainmodel.Usagef("item id %q is not a safe single path segment: staging refuses to build a path from it", itemID)
	}
	if drainmodel.IsPoolLaneName(itemID) {
		return drainmodel.Usagef("item id %q has the shape of a pool or desk lane name (lane-*, express-*, desk-*): staging refuses to build a path from it", itemID)
	}
	return nil
}

// checkLaneID refuses a lane id that is not safe as a single path segment before
// staging builds any path from it.
func CheckLaneID(laneID string) error {
	if IsUnsafePathSegment(laneID) {
		return drainmodel.Usagef("lane id %q is not a safe single path segment: staging refuses to build a path from it", laneID)
	}
	return nil
}

// stagedItem is what staging reads of an item: the fields the brief is rendered from. It is
// the item record's own JSON, read through the item package's show face so the columns and
// their meanings stay in one place.
type StagedItem struct {
	Delivery         boundary.DeliveryDecision `json:"-"`
	ItemID           string                    `json:"item_id"`
	Kind             string                    `json:"kind"`
	IntakeSource     string                    `json:"intake_source"`
	Category         string                    `json:"category"`
	RoadmapMilestone string                    `json:"roadmap_milestone"`
	FiledBy          string                    `json:"-"`
	Title            string                    `json:"title"`
	BodyRef          string                    `json:"body_ref"`
	Task             string                    `json:"task"`
	DesignDoc        string                    `json:"design_doc"`
	Seat             string                    `json:"seat"`
	Workflow         string                    `json:"workflow"`
	TrunkRepair      bool                      `json:"trunk_repair"`
	AllowedPaths     []string                  `json:"allowed_paths"`
	Topics           []string                  `json:"-"`
	// DesignLineage is the depends-on design lineage of the item (see designLineage), and
	// DocumentDependencies the store rows it was walked from. Neither is part of the payload.
	DesignLineage        []string                  `json:"-"`
	DocumentDependencies []item.DocumentDependency `json:"-"`
	FiledRequest         bool                      `json:"-"`
	Criteria             []struct {
		CriterionID string `json:"criterion_id"`
		Text        string `json:"text"`
	} `json:"criteria"`
}

// DocsDocumentPattern finds a design document path in a worker's report. A path may carry a
// repository subdirectory before its docs/ segment (for example wharf/docs/design/foo.md).
var DocsDocumentPattern = regexp.MustCompile(`(?:[A-Za-z0-9._-]+/)*docs/[A-Za-z0-9._/-]+\.md`)

// hasDocsSegment reports whether a repo-relative path has a docs/ segment at its root or below
// a subdirectory.
func hasDocsSegment(p string) bool {
	return strings.HasPrefix(p, "docs/") || strings.Contains(p, "/docs/")
}

// isPathByte reports whether b can be part of a repository path token.
func isPathByte(b byte) bool {
	return b == '/' || b == '\\' || b == '_' || b == '-' || b == '.' ||
		(b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

// continuesPath reports whether s[i:] continues a path token, so a match ending before i is a
// prefix of a longer name (foo.md/other, foo.mdx) and not a document path. A sentence period
// after the match does not continue it.
func continuesPath(s string, i int) bool {
	if i >= len(s) {
		return false
	}
	b := s[i]
	if b == '.' {
		return i+1 < len(s) && isPathByte(s[i+1]) && s[i+1] != '.'
	}
	return isPathByte(b)
}

// checkDocPath accepts a clean repo-relative Markdown path under a docs/ segment, or "".
func checkDocPath(p string) string {
	if p == "" || path.IsAbs(p) || p == ".." || strings.HasPrefix(p, "../") ||
		!strings.HasSuffix(p, ".md") || !hasDocsSegment(p) {
		return ""
	}
	return p
}

// conflictDocPath normalizes a design document reference from a conflict into a clean
// repo-relative Markdown path, or "" when the reference is not one. A repo-relative reference
// with a docs/ segment keeps its subdirectory prefix and must already be clean, so traversal
// such as wharf/../docs/x.md is refused rather than normalized. A relative reference
// (foo.md, ./foo.md, ../reference/x.md) resolves against the directory of bodyFile, the
// conflict's body document.
func conflictDocPath(raw, bodyFile string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || path.IsAbs(raw) || strings.Contains(raw, "://") || strings.ContainsAny(raw, "\\ \t\n") {
		return ""
	}
	if hasDocsSegment(raw) && !strings.HasPrefix(raw, "./") && !strings.HasPrefix(raw, "../") {
		if path.Clean(raw) != raw {
			return ""
		}
		return checkDocPath(raw)
	}
	return checkDocPath(path.Clean(path.Join(path.Dir(bodyFile), raw)))
}

// BlockConflictPaths is the fence of a design run answering a block conflict. A triage run
// writes its one document. A filed request has no item block, so its design run may update
// the design documents under docs/. Any other conflict allows the item's own document,
// the item's design document, every governing design document the conflict names (in its
// report text, for any obstacle kind, or in its cited decisions' sources), and the
// companion plan (<stem>-plan.md) of each governing design document. A design document of a
// nested companion plan keeps its subdirectory prefix, and a relative design reference
// resolves against the plan's directory.
func BlockConflictPaths(recorded StagedItem, c item.Conflict) []string {
	file, _, _ := strings.Cut(c.BodyRef, "#")
	if c.TriageVersion != "" {
		return []string{file}
	}
	if c.BodyRef == "" {
		// The item's own design document is writable whatever tree it sits in: docs/ covers the
		// usual layout, and a nested design document (wharf/docs/...) is added by name.
		paths := []string{"docs/"}
		if own := conflictDocPath(recorded.DesignDoc, ""); own != "" && !strings.HasPrefix(own, "docs/") {
			paths = append(paths, own)
		}
		return paths
	}
	paths := []string{file}
	add := func(p string) {
		if p == "" {
			return
		}
		for _, have := range paths {
			if have == p {
				return
			}
		}
		paths = append(paths, p)
	}
	designDoc := recorded.DesignDoc
	if designDoc == "" {
		designDoc = item.CompanionParentPath(file)
	}
	add(conflictDocPath(designDoc, file))
	// Every governing document of the depends-on lineage is writable, whether or not the
	// conflict text or its cited decisions name it.
	for _, doc := range recorded.DesignLineage {
		add(conflictDocPath(doc, file))
	}
	// A governing document the report names is editable by the answer whatever the obstacle
	// kind: the decision it records may be the one the answer has to change.
	for _, loc := range DocsDocumentPattern.FindAllStringIndex(c.Text, -1) {
		// A match inside a longer token is a tail of an absolute path, a URL, or a longer name.
		if loc[0] > 0 && isPathByte(c.Text[loc[0]-1]) {
			continue
		}
		if continuesPath(c.Text, loc[1]) {
			continue
		}
		add(conflictDocPath(c.Text[loc[0]:loc[1]], file))
	}
	// A cited decision's source names its governing document before any fragment (#...).
	for _, cited := range c.CitedDecisions {
		src, _, _ := strings.Cut(cited.Source, "#")
		add(conflictDocPath(src, file))
	}
	// Each governing document's companion plan (<stem>-plan.md) travels with it. The item's own
	// design document is governing too when the conflict's body ref is that document, so its
	// companion plan is expanded even though it sits at paths[0].
	expand := append([]string(nil), paths[1:]...)
	if recorded.DesignDoc != "" && conflictDocPath(recorded.DesignDoc, file) == file {
		expand = append([]string{file}, expand...)
	}
	for _, doc := range expand {
		if hasDocsSegment(doc) && !strings.HasSuffix(doc, "-plan.md") {
			add(strings.TrimSuffix(doc, ".md") + "-plan.md")
		}
	}
	return paths
}

// readStagedItem answers one item's staged fields from one store. It is package-level because
// staging is not the only reader: a resume re-derives the item's fence before it continues a
// run, and the two readers must agree on what the item says.
func ReadStagedItem(ctx context.Context, storePath, root, itemID string) (StagedItem, error) {
	if itemID == "" {
		return StagedItem{}, drainmodel.Usagef("staging needs an item: a brief is about one item")
	}
	r, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return StagedItem{}, drainmodel.Incompatiblef("opening the store %s: %v", storePath, err)
	}
	defer r.Close()
	var env record.Envelope
	var delivery boundary.DeliveryDecision
	var filedBy string
	var topics []string
	var storeDeps []item.DocumentDependency
	if err := r.ReadTx(ctx, func(reader *store.Reader) error {
		found, err := item.ReadStored(reader, itemID, root)
		if err != nil {
			return err
		}
		env = found
		delivery, err = boundary.ReadDelivery(reader, itemID)
		if err != nil {
			return err
		}
		filedBy, _ = requestmeta.Filer(reader, itemID)
		topics, err = item.ItemTopics(reader, itemID)
		if err != nil {
			return err
		}
		storeDeps, err = item.ListDocumentDependencies(reader)
		return err
	}); err != nil {
		return StagedItem{}, drainmodel.Externalf("reading item %s: %v", itemID, err)
	}
	var recorded StagedItem
	if err := json.Unmarshal(env.Payload, &recorded); err != nil {
		return StagedItem{}, drainmodel.Internalf("reading item %s's payload: %v", itemID, err)
	}
	recorded.Delivery = delivery
	recorded.FiledBy = filedBy
	recorded.Topics = topics
	recorded.DocumentDependencies = storeDeps
	bodyFile, _, _ := strings.Cut(recorded.BodyRef, "#")
	seeds := []string{bodyFile}
	if recorded.DesignDoc != "" {
		seeds = append(seeds, conflictDocPath(recorded.DesignDoc, bodyFile))
	} else {
		seeds = append(seeds, conflictDocPath(item.CompanionParentPath(bodyFile), bodyFile))
	}
	recorded.DesignLineage = designLineage(root, seeds, storeDeps)
	return recorded, nil
}

func WorktreeInProgress(gitDir string) bool {
	for _, name := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "BISECT_LOG", "rebase-merge", "rebase-apply"} {
		if _, err := os.Stat(filepath.Join(gitDir, name)); err == nil {
			return true
		}
	}
	return false
}

// LaneBranch is the branch a lane's worktree commits onto, so a candidate is a named ref
// rather than an anonymous detached head. The loop's reset and the stager's worktree
// creation must name the same branch, so both use this.
//
// The branch is scoped by the lane root and not by the lane alone, because every lane root
// of a repository shares that repository's refs: `canary/lanes` and `.tillr/lanes` both
// staging `lane-1` are two lanes, and a branch named only for the lane makes the second one
// fail on `fatal: cannot force update the branch 'tillr/lane-1' used by worktree at ...`.
func LaneBranch(laneRoot, lane string) string {
	return "tillr/" + LaneRootScope(laneRoot) + "/" + lane
}

// laneRootScope names one lane root in a ref: its last path component, made readable, and a
// short hash of the absolute path. The component is what an operator reads in
// `git log --all --graph`; the hash is what keeps two roots apart when their last components
// match, which is the normal case — a repository's own `.tillr/lanes` and the canary's
// `canary/lanes` are both `lanes`.
func LaneRootScope(laneRoot string) string {
	abs, err := filepath.Abs(laneRoot)
	if err != nil {
		abs = filepath.Clean(laneRoot)
	}
	sum := sha256.Sum256([]byte(abs))
	return SanitizeRefComponent(filepath.Base(abs)) + "-" + hex.EncodeToString(sum[:4])
}

// sanitizeRefComponent keeps a path component typeable in a ref: git allows more than a
// shell prompt does, and a branch name an operator cannot paste back is a diagnostic of its
// own. Anything outside [a-z0-9_-] becomes a dash, and a component that sanitizes to nothing
// (the root directory) is `lane`.
func SanitizeRefComponent(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "lane"
	}
	return out
}

// branchHolder answers the worktree, other than target, that has branch checked out, or ""
// when no worktree claims it. `git worktree list` is the only source for that: a branch a
// live worktree has checked out cannot be updated with `-B`, whatever the caller believes
// about the registration.
func BranchHolder(ctx context.Context, repo, branch, target string) (string, error) {
	worktrees, err := boundary.ListWorktrees(ctx, repo)
	if err != nil {
		return "", err
	}
	for _, wt := range worktrees {
		if wt.Branch != "refs/heads/"+branch {
			continue
		}
		if SamePath(wt.Path, target) {
			continue
		}
		return wt.Path, nil
	}
	return "", nil
}

// refuseBranchHeld refuses a lane whose branch a worktree at another path has checked out,
// naming that worktree and — when its path is the lane layout's — the lane root it belongs
// to. The holder is a lane directory moved aside rather than deleted, or a registration an
// earlier layout left behind; staging does not remove either, because a worktree it did not
// create may hold a candidate nobody has judged.
func RefuseBranchHeld(lane, laneRoot, branch, holder string) error {
	owner := ""
	if filepath.Base(holder) == WorktreeDir {
		owner = fmt.Sprintf(" in the lane root %s", filepath.Dir(filepath.Dir(holder)))
	}
	return lanepool.LaneRefusalf(lane, drainmodel.ReasonLaneBranchHeld, fmt.Sprintf("remove the holding worktree (git worktree remove %s), or stage a different lane id", holder),
		"lane %s in %s cannot be staged: its branch %s is checked out by the worktree at %s%s, and a branch is checked out by one worktree at a time. A lane root scopes the branch, so this holder is a lane directory that was moved rather than deleted, or a registration an earlier layout left; staging does not delete a worktree it did not create. Remove it (git worktree remove %s) or stage a different lane id",
		lane, laneRoot, branch, holder, owner, holder)
}

// samePath answers whether two paths name the same directory, comparing absolute spellings
// and resolving symbolic links where both exist: `git worktree list` reports the canonical
// path, and a lane root reached through a symlink would otherwise never match the worktree
// it names.
func SamePath(a, b string) bool {
	abs := func(p string) string {
		if resolved, err := filepath.Abs(p); err == nil {
			return resolved
		}
		return filepath.Clean(p)
	}
	if abs(a) == abs(b) {
		return true
	}
	ra, errA := filepath.EvalSymlinks(abs(a))
	rb, errB := filepath.EvalSymlinks(abs(b))
	return errA == nil && errB == nil && ra == rb
}

// placeholder is one `{{NAME}}` the template carries.
var Placeholder = regexp.MustCompile(`\{\{([A-Z0-9_]+)\}\}`)

// briefValue is one template value and the item field it was rendered from. The field is the
// name the store's own record uses, so a refusal names the value an operator edits rather
// than the renderer's variable. It is empty for a fact about this run (the sha, the date,
// the lane's own paths), which no item field can be at fault for.
type BriefValue struct {
	Placeholder string
	Text        string
	Field       string
}

// briefValues is the template's values in the order a brace pair is attributed: the item's
// own fields first, in the order an operator reads them, then the run's facts. It is a slice
// rather than a map so two values carrying the same field (the title reaches both the
// header and the Task section) are reported as the field an operator would name, in a
// stable order, rather than as whichever placeholder a map happened to visit first.
type BriefValues []BriefValue

// itemFieldOrder is the order the item's fields are attributed in. The title is first of
// the non-id fields because it is the value an operator reads first, and because it also
// appears inside the Task section: a title carrying a brace pair must be reported as the
// title, not as the body reference it is next to.
var ItemFieldOrder = []string{"item_id", "title", "body_ref", "criteria", "allowed_paths"}

// byName answers the values keyed by the placeholder the template spells.
func (v BriefValues) ByName() map[string]string {
	values := make(map[string]string, len(v))
	for _, value := range v {
		values[value.Placeholder] = value.Text
	}
	return values
}

// braceLiteralsFile is the lane file that tells an adapter's preflight how many `{{` pairs
// the staged brief carries on purpose, because they are the item's own text.
const BraceLiteralsFile = "brace-literals"

var SavedWordsHeading = regexp.MustCompile(`(?m)^## Saved (idea|request) words \(verbatim; [0-9]+ bytes\)$`)

// braceLiteralCount counts the `{{` pairs the adapter's preflight will see in a brief: those
// before the saved-words suffix, outside the quoted lines of the recorded sections. It is the
// same text preflight.sh checks, so what staging states is what the adapter counts.
func BraceLiteralCount(brief string) int {
	if loc := SavedWordsHeading.FindStringIndex(brief); loc != nil {
		brief = brief[:loc[0]]
	}
	count, recorded := 0, false
	for _, line := range strings.Split(brief, "\n") {
		switch {
		case line == "## Answered owner questions" || line == "## Design answers" || line == "## Retry reasons":
			recorded = true
		case strings.HasPrefix(line, "## "):
			recorded = false
		case recorded && strings.HasPrefix(line, ">"):
			continue
		}
		count += strings.Count(line, "{{")
	}
	return count
}

// renderBrief fills the template's placeholders and answers the brief.
//
// Two refusals make the result safe to launch. A placeholder the values do not carry is an
// unfilled template, refused by name. A brace pair the template itself carries outside its
// placeholders is the template's fault, and is refused naming the template. A brace pair in
// a value is the item's own text and is carried intact (see braceLiteralsFile).
//
// The template's specimens of a form this brief is not (its commented main-checkout header
// block, which carries placeholders of its own) are dropped before filling, because a
// commented placeholder would fail all of those checks.
func RenderBrief(templatePath, itemID string, values BriefValues) (string, error) {
	return RenderBriefWithEnding(templatePath, itemID, values, run.EndingFooter)
}

func RenderBriefWithEnding(templatePath, itemID string, values BriefValues, capability string) (string, error) {
	if templatePath == "" {
		return "", drainmodel.Usagef("staging needs a brief template: pass --brief-template <path> naming tools/tillr-run/backends/brief-template.md")
	}
	raw, err := os.ReadFile(templatePath)
	if err != nil {
		return "", drainmodel.Externalf("reading the brief template %s: %v", templatePath, err)
	}
	provided := values.ByName()
	body := DropTemplateComments(string(raw))
	if capability == run.EndingCallSuspends || capability == run.EndingCallBlocks {
		body, err = briefending.CallEndingBrief(body)
		if err != nil {
			return "", err
		}
	}
	missing := []string{}
	for _, found := range Placeholder.FindAllStringSubmatch(body, -1) {
		if _, ok := provided[found[1]]; !ok {
			missing = append(missing, found[1])
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return "", drainmodel.Externalf("the brief template %s carries %s, which staging has no value for: a brief is refused rather than launched with an unfilled placeholder (the adapters refuse one too)",
			templatePath, strings.Join(Dedupe(missing), ", "))
	}
	// The template's own residue: a brace pair that is not one of its placeholders, and so
	// cannot be filled from any value. That is the template's fault, and it would refuse
	// every item staged from it, so it is refused before any item is blamed for it.
	if strings.Contains(Placeholder.ReplaceAllString(body, ""), "{{") {
		return "", drainmodel.Externalf("the brief template %s carries a '{{' that is not one of its placeholders: the template is the thing to fix, not the item, and a brief is refused rather than launched with an unfilled placeholder", templatePath)
	}
	if provided["LEFT_UNDONE_RULE"] == "" {
		body = strings.ReplaceAll(body, "\n\n{{LEFT_UNDONE_RULE}}\n\n", "\n\n")
		body = strings.ReplaceAll(body, "\n{{LEFT_UNDONE_RULE}}\n", "\n")
	}
	// A brace pair in a value is carried intact: the substitution below is one pass, so text
	// that looks like a placeholder is never filled again. Staging records how many such pairs
	// the brief carries (braceLiteralsFile), which is how the adapter's preflight tells them
	// from an unfilled placeholder.
	rendered := Placeholder.ReplaceAllStringFunc(body, func(found string) string {
		return provided[Placeholder.FindStringSubmatch(found)[1]]
	})
	return rendered, nil
}

func ScopedUnprovedBaseNotice(ctx context.Context, root, storePath, baseSHA, greenSHA, capability string, predicted []string) (string, bool) {
	dir, dirErr := heavy.Directory(ctx, root)
	if dirErr != nil {
		if greenSHA == "" || greenSHA != baseSHA {
			return UnprovedBaseNotice(baseSHA, greenSHA, capability), true
		}
		return "", false
	}
	if _, statErr := os.Stat(filepath.Join(dir, heavy.CheckWatermarksFile)); os.IsNotExist(statErr) {
		if greenSHA == "" || greenSHA != baseSHA {
			return UnprovedBaseNotice(baseSHA, greenSHA, capability), true
		}
		return "", false
	}
	activeChecks, _ := heavy.ReadActiveHeavyDeclarations(root)
	wm, wmErr := heavy.ReadCheckWatermarks(ctx, root, dir, storePath, activeChecks)
	if wmErr != nil && len(wm.Checks) == 0 {
		return UnprovedBaseNotice(baseSHA, greenSHA, capability), true
	}
	ids := make([]string, 0, len(wm.Checks))
	for id := range wm.Checks {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var overlapping []heavy.CheckWatermark
	for _, id := range ids {
		c := wm.Checks[id]
		if len(predicted) > 0 {
			overlap, _ := heavy.WatermarkScopesOverlap(predicted, c)
			if !overlap {
				continue
			}
		}
		if c.Status == "green" && c.GreenCommit != "" {
			if c.GreenCommit == baseSHA {
				continue
			}
			if anc, err := fixer.TrunkAncestor(ctx, root, baseSHA, c.GreenCommit); err == nil && anc {
				continue
			}
		}
		overlapping = append(overlapping, c)
	}
	if len(overlapping) == 0 {
		return "", false
	}
	return UnprovedBaseNotice(baseSHA, greenSHA, capability, overlapping...), true
}

// unprovedBaseNotice warns a worker when its lane starts from a commit other than
// refs/tillr/green so unrelated trunk failures are reported as a trunk obstacle rather
// than fixed inside the item.
func UnprovedBaseNotice(baseSHA, greenSHA, capability string, overlapping ...heavy.CheckWatermark) string {
	where := "no proved green commit is recorded yet"
	if greenSHA != "" {
		where = "the proved green commit is " + boundary.ShortSHA(greenSHA)
	}
	report := "naming the failing checks in `CHECKS:` and this base in `BASE:`, as described under Report shape"
	if capability == run.EndingCallSuspends || capability == run.EndingCallBlocks {
		report = "calling `obstacle` with `kind: \"trunk\"`, the failing checks in `checks`, and this base in `base`"
	}
	detail := ""
	if len(overlapping) > 0 {
		parts := make([]string, 0, len(overlapping))
		for _, c := range overlapping {
			status := c.Status
			if status == "" {
				status = "unknown"
			}
			if status == "green" && c.GreenCommit != "" {
				status = "green at " + boundary.ShortSHA(c.GreenCommit)
			}
			if c.FixerItem != "" {
				parts = append(parts, fmt.Sprintf("%s (%s, fixer: %s)", c.CheckID, status, c.FixerItem))
			} else {
				parts = append(parts, fmt.Sprintf("%s (%s)", c.CheckID, status))
			}
		}
		detail = " Overlapping checks not green at this base: " + strings.Join(parts, ", ") + "."
	}
	return fmt.Sprintf(
		"Base verification notice: the lane starts at %s (%s).%s "+
			"This notice is not an item hold. Continue unrelated work without fixing inherited failures. "+
			"Use a `trunk` obstacle only if a named inherited failure blocks this item (%s).",
		boundary.ShortSHA(baseSHA), where, detail, report,
	)
}

// dropTemplateComments removes every HTML comment in the template. A comment is the
// template's note to its maintainers — a specimen of a form this brief is not, or how the
// template is filled — and a brief is read by a worker nobody answers, for whom such a note
// reads as part of the task. Measured on 2026-11-18: at one Sol 6.2 stop point, 0 of 8
// replays continued with the leading note in the brief and 8 of 8 without it. Values are
// substituted after this, so a comment inside an item's own text is never touched.
func DropTemplateComments(body string) string {
	var out strings.Builder
	rest := body
	for {
		start := strings.Index(rest, "<!--")
		if start < 0 {
			out.WriteString(rest)
			return out.String()
		}
		end := strings.Index(rest[start:], "-->")
		if end < 0 {
			out.WriteString(rest)
			return out.String()
		}
		out.WriteString(rest[:start])
		rest = strings.TrimPrefix(rest[start+end+len("-->"):], "\n")
	}
}

// dedupe answers the names once each, in order, so a template that names a missing
// placeholder twice is reported once.
func Dedupe(names []string) []string {
	seen := make(map[string]bool, len(names))
	out := make([]string, 0, len(names))
	for _, name := range names {
		if seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// DesignDocumentRule instructs build-type seats not to edit design documents, and instead
// to end with an obstacle naming the document and needed edit so the design seat makes it.
const DesignDocumentRule = "Only an item's designer changes a design document: when the change needs a design document edited, do not make the edit; end with an obstacle that names the document and the edit needed, so the design seat makes it."

// FiledRequestFlawRule instructs worker seats on filed requests to finish buildable work
// and submit a left-undone list rather than stopping unless nothing can be built (P7).
const FiledRequestFlawRule = "On a filed request, when you meet a flaw or a sentence or criterion you cannot carry out (`other-seat`, `tree-does-not-establish`, `tree-contradicts`, or `ruling-forbids`) that leaves other work buildable, finish the rest, commit, and submit a `left_undone` list (via `land` or a `LEFT-UNDONE:` JSON block before `RESULT: done`); end with `OBSTACLE: definition` only when nothing can be built (P7)."

// LeftUndoneBriefRule is the brief's Finishing/Report-shape instruction for partial
// completion (`LEFT-UNDONE:` / `left_undone`), rendered only for filed requests that carry
// request_words.
const LeftUndoneBriefRule = "On a filed request, when you meet a sentence or criterion you cannot carry out (`other-seat`, `tree-does-not-establish`, `tree-contradicts`, or `ruling-forbids`) while other work can still be built, finish the rest, commit, and list what you left undone: in `LEFT-UNDONE:` as a JSON array of `{\"quote\" | \"criterion_id\", \"reason\", \"evidence\"}` objects immediately before `RESULT: done` (or in `left_undone` when calling `land`). A `criterion_id` must name a filer criterion of this item, never a standard criterion (`c1`..`c4`); when the request has no filer criteria or none fits, omit `criterion_id` and copy the sentence by `quote` alone. Do not list scope that an amendment already deferred: it does not belong in `left_undone`. End with `OBSTACLE: definition` only when nothing can be built."

// LeftUndoneRuleFor returns LeftUndoneBriefRule when filedRequest is true, or "" for
// generated items without request_words.
func LeftUndoneRuleFor(filedRequest bool) string {
	if !filedRequest {
		return ""
	}
	return LeftUndoneBriefRule
}

// DesignProvenanceRule instructs the design seat to record designer and operator decisions
// as theirs, and never to present an unquoted decision as an owner ruling (design D-JL19).
const DesignProvenanceRule = "A decision the designer or operator made (including a filed request and any mechanism, format, field names, or rejected alternatives the design seat writes) is recorded as theirs — never presented as the owner's ruling, and marked in prose and Decision Ledger rows as the designer's (or from an operator request) that the owner may overturn — and only a quoted owner statement is recorded as an owner ruling (quoting the owner's dated words verbatim)."

// DesignOpenQuestionRule enforces docs/reference/operating-rulings.md §2.2a (open-question
// gate for design documents) in design-seat briefs, along with the zero-OQ stage requirement.
const DesignOpenQuestionRule = "Open-question gate (§2.2a): zero open questions is a valid and preferred outcome when standing rulings and standard engineering practice already decide the design. Apply standing rulings (Principle Zero / `R-OD1`, generic language-agnostic core, convention over configuration, no silent fallbacks) as hard constraints that prune options before writing any OQ. Open an OQ only for (a) a genuine unresolved product/policy call, or (b) a real contradiction between two standing rulings (naming the exact contradiction) — never to re-confirm an uncontested ruling or rubber-stamp standard engineering (such as exponential backoff). When a request or design collides with standing rulings or requires owner rulings, author and commit a `status: draft` (`stage: DESIGN`) design doc under `docs/design/` with explicit Vantage `OQ-*` open questions rather than aborting with a raw `OBSTACLE: owner` without a design doc (reserve `OBSTACLE: owner` for genuine non-design operational/access/account blockers that do not belong in a design doc). When zero unanswered questions remain, set `status: accepted` and `stage: DECIDED`; otherwise keep an open question directive (leaving `stage: DESIGN` / `status: in-review` with zero unanswered questions trips `design-zero-oq-stage-mismatch`)."

// DesignCompanionPlanRule enforces docs/reference/operating-rulings.md §2.4 (companion
// plans are general advice, updated in place without blob-SHA restamping) in design-seat briefs.
const DesignCompanionPlanRule = "Companion plans (`<topic>-plan.md`) are general advice (§2.4): whenever you edit a design document and a companion `<topic>-plan.md` exists, update the companion plan in the same commit when requirements, decisions, or task scope changed (no `**Design stamped at:**` blob stamp is required; leave the `plan` seat as the last defense on plan quality)."

// PlanCompanionSchemaRule states the required companion-plan frontmatter and task heading
// schema upfront in plan-seat briefs so pre-gate companion-plan validation does not reject
// missing frontmatter or malformed task headings.
const PlanCompanionSchemaRule = "Companion-plan schema (when writing or updating a `<stem>-plan.md` companion plan): frontmatter must include `status: accepted`, `stage: DECIDED`, `planning-actions: none`, and `depends-on` naming `<stem>.md`; under `## Tasks`, every task heading must use `### Task <local_id>: <Title>` (for example `### Task s1: Build feature`, never `### Task 1 — ...`), with `- **After:**`, `- **Seat:**`, `- **Waits on questions:**`, and `- **Criteria:**`. Accepted metadata values: `- **Waits on questions:** none` is the literal word `none` alone, with no trailing prose; otherwise each backticked `<doc>#<id>` names a repository-relative document and an open question, optionally followed by ` — <reason>`, and an unmarked prose question adds its heading anchor and the quoted question in parentheses. The full cancellation line is `- **Cancelled by ruling:** `<doc>#<id>` — <reason>`; it is only for a task a documented ruling genuinely cancels, and the backticked reference must name that ruling. Never put completed-commit prose in either field, never use cancellation to record an already-landed task, and never invent a ruling. Keep explanatory history (rationale, why a question was settled) in the body prose outside these fields; the ` — <reason>` after a valid reference is a short label only. Before offering an edited companion plan, validate it store-free with `tillr-item sync --check-plan docs/design/<stem>-plan.md --root . --json` and fix every finding it reports."

// DesignDecisionRule instructs the build seat, on its first turn, to check the governing
// design decisions and to hand a design change it needs to the design seat (D-PSS2).
const DesignDecisionRule = "On turn 1, before editing code, check the governing docs/design/ decisions for this task. When fulfilling the task alters or requires a design decision those documents do not settle, stop immediately without editing and end with `OBSTACLE: definition` (with `CRITERIA:`, `EVIDENCE:`, and `DECISIONS:` where applicable) so the design seat updates docs/design/ first."

// carriesDesignDecisionRule answers whether a seat's brief carries DesignDecisionRule.
func CarriesDesignDecisionRule(seat string) bool {
	return seat == "build"
}

// carriesDesignDocumentRule answers whether a seat's brief carries DesignDocumentRule.
func CarriesDesignDocumentRule(seat string) bool {
	switch seat {
	case "build", "edit", "docs", "test-write", "tricky":
		return true
	default:
		return false
	}
}

// carriesDesignProvenanceRule answers whether a seat's brief carries DesignProvenanceRule.
func CarriesDesignProvenanceRule(seat string) bool {
	return seat == "design"
}

// carriesDesignOpenQuestionRule answers whether a seat's brief carries DesignOpenQuestionRule.
func CarriesDesignOpenQuestionRule(seat string) bool {
	return seat == "design"
}

// carriesDesignCompanionPlanRule answers whether a seat's brief carries DesignCompanionPlanRule.
func CarriesDesignCompanionPlanRule(seat string) bool {
	return seat == "design"
}

// CarriesPlanCompanionSchemaRule answers whether a seat's brief carries PlanCompanionSchemaRule.
func CarriesPlanCompanionSchemaRule(seat string) bool {
	return seat == "plan"
}

// seatLines describes every mapped seat in stable order, without choosing a backend.
func SeatLines(policy *policy.Policy) string {
	if policy == nil {
		return "No seats are mapped by the policy in force."
	}
	names := policy.SeatNames()
	if len(names) == 0 {
		return "No seats are mapped by the policy in force."
	}
	readOnly := make(map[string]bool, len(policy.ReadOnlySeats))
	for _, name := range policy.ReadOnlySeats {
		readOnly[name] = true
	}
	lines := make([]string, 0, len(names))
	for _, name := range names {
		line := "- `" + name + "`"
		if readOnly[name] {
			line += " (read-only)"
		}
		if purpose := policy.SeatPurposes[name]; purpose != "" {
			line += " — " + strings.Join(strings.Fields(purpose), " ")
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// wallWords is the brief's Timeout line: the wall in seconds with its unit, or "none" for
// a run that carries no wall at all.
func WallWords(timeoutMS int) string {
	if timeoutMS <= 0 {
		return "none"
	}
	return fmt.Sprintf("%d seconds", timeoutMS/1000)
}

func TaskField(recorded StagedItem) string {
	if strings.Contains(recorded.Task, "{{") || strings.Contains(recorded.Task, "}}") {
		return "task"
	}
	return "body_ref"
}

// taskSection is the brief's statement of the work: the item's title as the outcome, and
// where the item's own words are. Staging carries the body reference rather than a copy of
// the document, because the document is the only copy and a copy would be a second place for
// it to rot.
func TaskSection(recorded StagedItem) string {
	if strings.TrimSpace(recorded.Task) != "" {
		text := recorded.Title + "\n\n" + recorded.Task
		if recorded.BodyRef != "" {
			text += fmt.Sprintf("\n\nThe item's body is %s. Staging carries that reference, not a copy: read it there.", recorded.BodyRef)
		}
		return text
	}
	if recorded.BodyRef == "" {
		return recorded.Title + "\n\nThe item carries no body reference: its criteria below are the whole of what it states."
	}
	return fmt.Sprintf("%s\n\nThe item's body is %s. Staging carries that reference, not a copy: read it there.", recorded.Title, recorded.BodyRef)
}

// conflictTask is the brief's statement of a conflict-fix run: the outcome is the item's
// own, and the fact the run must act on is that the candidate's change no longer squashes
// onto the trunk it has to land on.
func ConflictTask(recorded StagedItem, conflict ConflictBrief, continued bool) string {
	if continued && !conflict.ResetToTrunk {
		task := fmt.Sprintf("%s\n\nThe candidate's change (head %s) does not squash onto the moved trunk (%s). This retained checkout holds your change: reconcile it with the trunk, resolve the conflicts below, and commit the resolution. The earlier run was %s, and its head is pinned at refs/tillr/runs/%s.",
			recorded.Title, conflict.HeadSHA, conflict.TrunkSHA, conflict.OriginalRunID, conflict.OriginalRunID)
		if conflict.PreparedHead != "" && conflict.PreparedHead != conflict.HeadSHA {
			task += fmt.Sprintf(" The pinned ref is %s: your change plus the loop's own commit retiring this item's block. The retained checkout holds your head %s without that retirement; the loop retires the block again after your fix.", conflict.PreparedHead, conflict.HeadSHA)
		}
		return task
	}
	intro := "This is the item's one conflict-fix run."
	if continued {
		intro = "Continuing your warm session on the moved trunk."
	}
	task := fmt.Sprintf("%s\n\n%s The candidate's change (head %s) does not squash onto the moved trunk (%s): re-apply it, resolve the conflicts below, and commit the resolution. Its first run was %s, and its head is pinned at refs/tillr/runs/%s so nothing is lost when this lane was reset.",
		recorded.Title, intro, conflict.HeadSHA, conflict.TrunkSHA, conflict.OriginalRunID, conflict.OriginalRunID)
	if conflict.PreparedHead != "" && conflict.PreparedHead != conflict.HeadSHA {
		task += fmt.Sprintf(" That pinned ref is %s: the change above plus the loop's own commit retiring this item's block. Re-apply %s only, not the pinned ref; the loop retires the block again after your fix.",
			conflict.PreparedHead, conflict.HeadSHA)
	}
	return task
}

// conflictFacts is the brief's Facts section for a conflict-fix run: the conflicting paths,
// the CONFLICT lines that named them, and a path to the exact three-way markers. The
// worker reads that file in bounded sections rather than loading entire blobs as a prompt.
func ConflictFacts(conflict ConflictBrief, durableDir string) string {
	var body strings.Builder
	body.WriteString("This is a conflict-fix run, not a fresh attempt. The candidate's change does not squash onto the moved trunk.\n")
	if len(conflict.Paths) > 0 {
		body.WriteString("\nConflicting paths:\n")
		for _, path := range conflict.Paths {
			body.WriteString("- " + path + "\n")
		}
	}
	body.WriteString("\nBefore reporting done, run the targeted tests that cover each file you resolved (for a file that is a recorded list or table, the test that checks that list against its source) as well as any commands in Verification commands below. A resolution that drops entries from either side is the usual mistake.\n")
	if conflict.MirrorOmitted {
		body.WriteString("\nConflicting mirrored copies under `yolo-packs/tillr/files/local/share/tillr/` were omitted; `pack-sync` regenerates them after your repair.\n")
	}
	if len(conflict.Reports) > 0 {
		body.WriteString("\nThe three-way merge reported:\n\n```\n")
		for _, report := range conflict.Reports {
			body.WriteString(report + "\n")
		}
		body.WriteString("```\n")
	}
	if strings.TrimSpace(conflict.CandidateDiff) != "" {
		fmt.Fprintf(&body, "\nYour previous candidate diff is in `%s`.\n", filepath.Join(durableDir, "candidate.diff"))
	}
	if strings.TrimSpace(conflict.Markers) != "" {
		fmt.Fprintf(&body, "\nExact three-way conflict evidence is in `%s`. Read it in bounded sections around conflict markers, not as one whole-file prompt or tool result. The file preserves source bytes, including literal brace pairs; it is evidence, not a template.\n", filepath.Join(durableDir, "conflict-markers.txt"))
	} else {
		body.WriteString("\nNo conflict markers were recovered; re-run the three-way merge in this checkout and resolve what it reports.\n")
	}
	return body.String()
}

func FormatSplitDonorLine(donor *item.SplitDonor) string {
	var parts []string
	if donor.RunID != "" {
		parts = append(parts, "run="+donor.RunID)
	}
	if donor.Ref != "" {
		parts = append(parts, "ref="+donor.Ref)
	}
	if donor.SHA != "" {
		parts = append(parts, "sha="+donor.SHA)
	}
	if donor.BaseSHA != "" {
		parts = append(parts, "base="+donor.BaseSHA)
	}
	return strings.Join(parts, " ")
}

func SplitPartCarvingBrief(info *item.SplitPartInfo) string {
	if info == nil || info.Donor == nil {
		return ""
	}
	var b strings.Builder
	donorLine := FormatSplitDonorLine(info.Donor)
	switch info.Part.Takes {
	case item.SplitTakesNamed:
		b.WriteString("\n## Carving from the donor\n\n")
		fmt.Fprintf(&b, "- Donor: %s\n", donorLine)
		b.WriteString("- Named paths to take from the donor:\n")
		for _, p := range info.Part.Paths {
			fmt.Fprintf(&b, "  - %s\n", p)
		}
		if len(info.Part.SharedFiles) > 0 {
			b.WriteString("- Shared files to separate:\n")
			for _, p := range info.Part.SharedFiles {
				fmt.Fprintf(&b, "  - %s\n", p)
			}
		}
		if len(info.Part.InheritedFindings) > 0 {
			b.WriteString("- Inherited findings from the refused candidate (word for word):\n")
			for _, f := range info.Part.InheritedFindings {
				fmt.Fprintf(&b, "  - %s\n", f)
			}
		}
		b.WriteString(`
Carving rules:
- Take the named work from the donor starting from the current trunk rather than rebuilding it.
- Change beyond the taken work only where needed for the share to stand alone or resolve conflicts.
- The named paths are instructions, not a write fence; your verifier judges whether you changed only what this share needs.
- Regenerate derived files (for example, the pack copy via ` + "`just pack-sync`" + `); never carve them from the donor.
`)
	case item.SplitTakesWhole:
		b.WriteString("\n## Donor candidate taken whole\n\n")
		fmt.Fprintf(&b, "- Donor taken whole: %s\n", donorLine)
		if len(info.Part.InheritedFindings) > 0 {
			b.WriteString("- Inherited findings from the refused candidate (word for word):\n")
			for _, f := range info.Part.InheritedFindings {
				fmt.Fprintf(&b, "  - %s\n", f)
			}
		}
	default:
		if len(info.Part.InheritedFindings) == 0 {
			return ""
		}
		b.WriteString("\n## Inherited findings from the refused candidate\n\n")
		fmt.Fprintf(&b, "- Donor: %s\n", donorLine)
		for _, f := range info.Part.InheritedFindings {
			fmt.Fprintf(&b, "- %s\n", f)
		}
	}
	return b.String()
}

func AppendLaneEnvFacts(root, durableDir, facts string) string {
	if root == "" {
		return facts
	}
	decls, err := settings.ReadLaneEnv(root)
	if err != nil || len(decls) == 0 {
		return facts
	}
	resolved := settings.ResolveLaneEnv(decls, os.LookupEnv)
	section := settings.FormatLaneEnvBriefSection(resolved, durableDir)
	if section == "" {
		return facts
	}
	trimmed := strings.TrimSpace(facts)
	if trimmed == "" || strings.HasPrefix(facts, "None carried:") || trimmed == "(none)" {
		return section
	}
	return strings.TrimRight(facts, "\n") + "\n\n" + section
}
