package boundary

import (
	"bytes"
	"context"
	"errors"
	"github.com/mschulkind-oss/tillr/subprocenv"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr/goflags"
	"github.com/mschulkind-oss/tillr/packmirror"
)

const TillrMirrorRoot = "yolo-packs/tillr/files/local/share/tillr/"

// PackMirrorModule reports whether path is a generated pack-mirror copy under
// TillrMirrorRoot that packmirror.Sync owns, returning its module name. Paths owned by
// pack-docs (such as tillr-loop/README.md or docs/) return false.
func PackMirrorModule(path string) (string, bool) {
	if path == packmirror.SupportRevisionRelPath || path == packmirror.SupportArchiveRelPath {
		return "tillr", true
	}
	if !strings.HasPrefix(path, TillrMirrorRoot) {
		return "", false
	}
	rest := strings.TrimPrefix(path, TillrMirrorRoot)
	module, rel, ok := strings.Cut(rest, "/")
	if !ok || rel == "" {
		return "", false
	}
	if module == packmirror.LoopModule {
		if rel == "README.md" {
			return "", false
		}
		return module, true
	}
	if module == packmirror.WorkflowsMount {
		return module, true
	}
	for _, shipped := range packmirror.Shipped {
		if module == shipped {
			return module, true
		}
	}
	return "", false
}

// FilterMirrorConflictReports splits git CONFLICT lines into non-mirror reports and the
// deduplicated pack-mirror module names whose mirrored copies conflicted.
func FilterMirrorConflictReports(reports []string, conflictPath func(string) string) ([]string, []string) {
	var nonMirror []string
	var mirrorModules []string
	seenModule := map[string]bool{}
	for _, report := range reports {
		if module, ok := PackMirrorModule(conflictPath(report)); ok {
			if !seenModule[module] {
				seenModule[module] = true
				mirrorModules = append(mirrorModules, module)
			}
			continue
		}
		nonMirror = append(nonMirror, report)
	}
	return nonMirror, mirrorModules
}

func HasPackManifest(ctx context.Context, worktree, rev string, git func(ctx context.Context, dir string, args ...string) (string, error)) (bool, error) {
	if worktree == "" || rev == "" {
		return false, nil
	}
	if git == nil {
		git = BoundaryGit
	}
	manifest, err := git(ctx, worktree, "ls-tree", rev, "--", "yolo-packs/tillr/pack.json")
	return manifest != "", err
}

// StagePackMirror renders only the shipped modules touched by this candidate, so
// unrelated candidates do not pick up pre-existing drift. The worker's fence has passed.
func StagePackMirror(
	ctx context.Context,
	worktree, baseSHA, headSHA, itemID string,
	git func(ctx context.Context, dir string, args ...string) (string, error),
) (bool, error) {
	defer TimeHandoffPhase(ctx, "pack_mirror")()
	if git == nil {
		git = BoundaryGit
	}
	paths, err := git(ctx, worktree, "diff", "--no-renames", "--name-only", "-z", baseSHA+".."+headSHA, "--", "tools/", TillrMirrorRoot, packmirror.WorkflowsDir)
	if err != nil || paths == "" {
		return false, err
	}
	// Match SHIPPED in the renderer. The standalone loop adapter is selected below.
	var selectedModules []string
	selectedSet := map[string]bool{}
	addModule := func(m string) {
		if !selectedSet[m] {
			selectedSet[m] = true
			selectedModules = append(selectedModules, m)
		}
	}
	changedPaths := strings.Split(paths, "\x00")
	for _, module := range packmirror.Shipped {
		for _, path := range changedPaths {
			if strings.HasPrefix(path, "tools/"+module+"/") || strings.HasPrefix(path, TillrMirrorRoot+module+"/") {
				addModule(module)
				break
			}
		}
	}
	// Mirror tools/tillr-loop/ (except README.md, owned by pack-docs).
	const loopSourcePrefix = "tools/tillr-loop/"
	const loopMirrorPrefix = TillrMirrorRoot + "tillr-loop/"
	for _, path := range changedPaths {
		if (strings.HasPrefix(path, loopSourcePrefix) && path != loopSourcePrefix+"README.md") ||
			(strings.HasPrefix(path, loopMirrorPrefix) && path != loopMirrorPrefix+"README.md") {
			addModule(packmirror.LoopModule)
			break
		}
	}
	// Mirror config/tillr/workflows/ and regenerate support-revision whenever any
	// runtime support file changes.
	for _, path := range changedPaths {
		if strings.HasPrefix(path, packmirror.WorkflowsDir+"/") || strings.HasPrefix(path, TillrMirrorRoot+packmirror.WorkflowsMount+"/") {
			addModule(packmirror.WorkflowsMount)
		}
		if packmirror.IsSupportFile(path) || path == packmirror.SupportRevisionRelPath || path == packmirror.SupportArchiveRelPath {
			addModule("tillr")
		}
	}
	if len(selectedModules) == 0 {
		return false, nil
	}
	hasManifest, err := HasPackManifest(ctx, worktree, headSHA, git)
	if err != nil || !hasManifest {
		return false, err
	}
	return syncAndStagePackMirrorModules(ctx, worktree, itemID, selectedModules, candidateChangesPackMirrorSync(changedPaths), git)
}

func candidateChangesPackMirrorSync(changedPaths []string) bool {
	for _, path := range changedPaths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		if strings.HasPrefix(path, "tools/tillr/packmirror/") || strings.HasPrefix(path, "tools/tillr/cmd/pack-mirror/") {
			return true
		}
	}
	return false
}

func runCandidatePackMirrorSync(ctx context.Context, worktree, itemID string, selectedModules []string) error {
	absWorktree, err := filepath.Abs(worktree)
	if err != nil {
		return drainmodel.Externalf("candidate pack-sync for %s: resolve worktree %s: %v", itemID, worktree, err)
	}
	modDir := filepath.Join(absWorktree, "tools", "tillr")
	runSpec := subprocenv.Tool(BoundaryGitEnv())
	runSpec.EnsureTrimpath = true
	runEnv := runSpec.Build()
	args := make([]string, 0, 6+len(selectedModules))
	args = append(args, "run", "-C", modDir)
	if goflags.TrimpathEnabledSlice(runEnv) {
		args = append(args, "-trimpath")
	}
	args = append(args, "./cmd/pack-mirror", "--sync", absWorktree)
	args = append(args, selectedModules...)
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = absWorktree
	runSpec.Apply(cmd)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		detail := strings.TrimSpace(out.String())
		if detail != "" {
			return drainmodel.Externalf("candidate pack-sync for %s failed: %v: %s", itemID, err, detail)
		}
		return drainmodel.Externalf("candidate pack-sync for %s failed: %v", itemID, err)
	}
	return nil
}

func SyncAndStagePackMirrorModules(
	ctx context.Context,
	worktree, itemID string,
	selectedModules []string,
	git func(ctx context.Context, dir string, args ...string) (string, error),
) (bool, error) {
	return syncAndStagePackMirrorModules(ctx, worktree, itemID, selectedModules, false, git)
}

func syncAndStagePackMirrorModules(
	ctx context.Context,
	worktree, itemID string,
	selectedModules []string,
	useCandidateSync bool,
	git func(ctx context.Context, dir string, args ...string) (string, error),
) (bool, error) {
	if len(selectedModules) == 0 {
		return false, nil
	}
	if git == nil {
		git = BoundaryGit
	}
	destinations := make([]string, 0, len(selectedModules)+2)
	destinations = append(destinations, packmirror.SupportArchiveRelPath)
	for _, module := range selectedModules {
		destinations = append(destinations, TillrMirrorRoot+module)
		if module == "tillr" {
			destinations = append(destinations, packmirror.SupportRevisionRelPath)
		}
	}
	if _, err := ClearGeneratedMirrorDrift(ctx, worktree, git); err != nil {
		return false, err
	}
	status := []string{"status", "--porcelain", "--untracked-files=all"}
	if out, err := git(ctx, worktree, status...); err != nil {
		return false, err
	} else if out != "" {
		return false, drainmodel.Externalf("pack-sync requires a clean candidate worktree: %s", strings.TrimSpace(out))
	}
	if useCandidateSync {
		if err := runCandidatePackMirrorSync(ctx, worktree, itemID, selectedModules); err != nil {
			return false, err
		}
	} else {
		var out bytes.Buffer
		if rc := packmirror.Sync(worktree, selectedModules, &out, &out); rc != 0 {
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			return false, drainmodel.Externalf("pack-sync for %s: exit %d: %s", itemID, rc, strings.TrimSpace(out.String()))
		}
	}
	// The renderer may not widen the maintenance commit beyond the selected mirrors.
	outside := append(status, "--", ".")
	for _, dst := range destinations {
		outside = append(outside, ":(exclude)"+dst)
	}
	if out, err := git(ctx, worktree, outside...); err != nil {
		return false, err
	} else if out != "" {
		return false, drainmodel.Externalf("pack-sync changed paths outside the selected mirrors: %s", strings.TrimSpace(out))
	}
	var toStage []string
	for _, dst := range destinations {
		exists, err := packMirrorDestinationExists(ctx, worktree, dst, git)
		if err != nil {
			return false, err
		}
		if exists {
			toStage = append(toStage, dst)
		}
	}
	if len(toStage) == 0 {
		return false, nil
	}
	if _, err := git(ctx, worktree, append([]string{"add", "--all", "--force", "--"}, toStage...)...); err != nil {
		return false, err
	}
	changed, err := git(ctx, worktree, "diff", "--cached", "--name-only")
	return changed != "", err
}

// generatedMirrorCopy reports whether path is a generated pack-mirror copy that may be cleared
// from a candidate worktree: a copy packmirror.Sync owns, or a copy pack-docs owns (the delivered
// docs tree and the tillr-loop README). Every other path is not mirror output.
func generatedMirrorCopy(path string) bool {
	if _, ok := PackMirrorModule(path); ok {
		return true
	}
	return strings.HasPrefix(path, TillrMirrorRoot+"docs/") || path == TillrMirrorRoot+packmirror.LoopModule+"/README.md"
}

// ClearGeneratedMirrorDrift restores every dirty generated pack-mirror copy in worktree to HEAD
// and removes the untracked ones, so a candidate carries no mirror drift into the fence or into
// staging. Dirt outside the mirror copies is left in place for the caller to refuse. It returns
// the cleared paths.
func ClearGeneratedMirrorDrift(ctx context.Context, worktree string, git func(ctx context.Context, dir string, args ...string) (string, error)) ([]string, error) {
	if git == nil {
		git = BoundaryGit
	}
	out, err := git(ctx, worktree, "status", "--porcelain", "-z", "--untracked-files=all", "--no-renames")
	if err != nil {
		return nil, err
	}
	var cleared []string
	for _, entry := range strings.Split(out, "\x00") {
		if len(entry) < 4 {
			continue
		}
		code, path := entry[:2], entry[3:]
		if !generatedMirrorCopy(path) {
			continue
		}
		switch {
		case code == "??":
			if err := os.Remove(filepath.Join(worktree, filepath.FromSlash(path))); err != nil && !errors.Is(err, os.ErrNotExist) {
				return cleared, err
			}
		case code[0] == 'A':
			if _, err := git(ctx, worktree, "rm", "-f", "-q", "--", path); err != nil {
				return cleared, err
			}
		default:
			if _, err := git(ctx, worktree, "restore", "--source=HEAD", "--staged", "--worktree", "--", path); err != nil {
				return cleared, err
			}
		}
		cleared = append(cleared, path)
	}
	return cleared, nil
}

// packMirrorDestinationExists reports whether dst is present in the worktree or the index.
// A deleted program whose mirror is already gone exists in neither and must not be passed
// to git add, which rejects an unmatched pathspec.
func packMirrorDestinationExists(ctx context.Context, worktree, dst string, git func(ctx context.Context, dir string, args ...string) (string, error)) (bool, error) {
	_, err := os.Lstat(filepath.Join(worktree, filepath.FromSlash(dst)))
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	indexed, err := git(ctx, worktree, "ls-files", "-z", "--", dst)
	if err != nil {
		return false, err
	}
	return indexed != "", nil
}
