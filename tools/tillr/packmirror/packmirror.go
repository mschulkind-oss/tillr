// Package packmirror renders the tillr pack mirror and rewrites README links that escape it.
package packmirror

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	pathpkg "path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mschulkind-oss/tillr/modules"
)

const (
	Repository                       = "https://github.com/mschulkind-oss/tillr/blob/main/"
	MirrorRoot                       = "yolo-packs/tillr/files/local/share/tillr"
	StatemapModule                   = "statemap"
	StatemapMirrorRoot               = "yolo-packs/statemap/files/local/share/statemap"
	StatemapSkillSrc                 = "yolo-packs/statemap/skills/statemap/SKILL.md"
	TillrStatemapSkillDst            = "yolo-packs/tillr/skills/statemap/SKILL.md"
	LoopModule                       = "tillr-loop"
	WorkflowsDir                     = "config/tillr/workflows"
	WorkflowsMount                   = "workflows"
	SupportRevisionRelPath           = "tools/tillr/buildstamp/support-revision"
	SupportRevisionBuildstampRelPath = "tillr/buildstamp/support-revision"
	SupportArchiveRelPath            = "tools/tillr/buildstamp/support.tar.gz"
	WebSourceDir                     = "tools/tillr-view/web"
	WebDistRel                       = "web/dist"
	WebDistDigestRel                 = "web/dist-source-digest"
)

// BuildOutputRe matches Python bytecode caches that are build outputs rather than source.
var BuildOutputRe = regexp.MustCompile(`(?:^|/)__pycache__/|\.pyc$`)

// IsMirrorExcluded reports whether a module-relative path is excluded from the
// pack mirror (Python bytecode caches, Go test files, and testdata fixtures).
func IsMirrorExcluded(rel string) bool {
	p := strings.TrimPrefix(filepath.ToSlash(rel), "./")
	if BuildOutputRe.MatchString(p) {
		return true
	}
	if strings.HasSuffix(p, "_test.go") {
		return true
	}
	if strings.HasPrefix(p, "testdata/") || strings.Contains(p, "/testdata/") {
		return true
	}
	return false
}

var (
	// LoopAdapter is the relative path to the standalone loop adapter executable.
	LoopAdapter = filepath.Join(LoopModule, LoopModule)

	// Shipped lists all shipped modules, including shared libraries and source-only modules.
	Shipped = modules.Mirrored()

	linkRe     = regexp.MustCompile(`\]\(([^)\s]+)\)`)
	absoluteRe = regexp.MustCompile(`^(?:[a-z][a-z0-9+.-]*:|/|#)`)
)

const usageText = `Render the tillr pack mirror and rewrite README links that escape it.

Usage: pack-mirror.py --sync <repo-root> [<module> ...]
       pack-mirror-links.py <module-root>
`

// Rewrite rewrites relative links in one README's text that escape the module root.
func Rewrite(text, directory string) string {
	dirSlash := filepath.ToSlash(directory)
	return linkRe.ReplaceAllStringFunc(text, func(match string) string {
		// match is "](target)"
		target := match[2 : len(match)-1]
		if absoluteRe.MatchString(target) {
			return match
		}
		p, anchor, hasHash := strings.Cut(target, "#")
		resolved := pathpkg.Clean(pathpkg.Join(dirSlash, p))
		if !strings.HasPrefix(resolved, "..") {
			return match
		}
		for strings.HasPrefix(resolved, "../") {
			resolved = resolved[3:]
		}
		suffix := ""
		if hasHash && anchor != "" {
			suffix = "#" + anchor
		}
		return "](" + Repository + resolved + suffix + ")"
	})
}

// RewriteReadmes walks root and rewrites escaping links in every README.md.
func RewriteReadmes(root string, stdout io.Writer) error {
	rewritten := 0
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || d.Name() != "README.md" {
			return nil
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		before := string(raw)
		relDir, err := filepath.Rel(root, filepath.Dir(p))
		if err != nil {
			return err
		}
		after := Rewrite(before, relDir)
		if after != before {
			if err := os.WriteFile(p, []byte(after), 0o644); err != nil {
				return err
			}
			rewritten++
		}
		return nil
	})
	if err != nil {
		return err
	}
	if stdout != nil {
		fmt.Fprintf(stdout, "pack-mirror-links: rewrote %d README(s) under %s\n", rewritten, root)
	}
	return nil
}

// CheckDestination refuses any symlinked ancestor between dest and root.
func CheckDestination(root, dest string) error {
	for parent := filepath.Dir(dest); parent != root; parent = filepath.Dir(parent) {
		next := filepath.Dir(parent)
		if next == parent {
			break
		}
		fi, err := os.Lstat(parent)
		if err == nil && fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing symlinked destination ancestor: %s", parent)
		}
	}
	return nil
}

type liveEntry struct {
	rel string
	src string
}

type desiredFile struct {
	data []byte
	perm fs.FileMode
}

// syncFileIndex is the repository file list of the Sync run in progress. Each module mirror
// filters it by prefix instead of spawning its own git ls-files, which dominated pack-sync's
// wall time. It is nil outside Sync, so direct callers keep listing per source directory.
var syncFileIndex *fileIndex

type fileIndex struct {
	root   string
	loaded bool
	files  []string
}

func gitListFiles(root, pathspec string) ([]string, error) {
	args := []string{"ls-files", "-z", "--cached", "--others", "--exclude-standard"}
	if pathspec != "" {
		args = append(args, "--", pathspec)
	}
	cmd := exec.Command("git", args...)
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	var files []string
	for _, raw := range bytes.Split(out, []byte{0}) {
		if len(raw) > 0 {
			files = append(files, string(raw))
		}
	}
	return files, nil
}

// listedUnder returns the indexed paths equal to sourceRel or inside it.
func listedUnder(files []string, sourceRel string) []string {
	var under []string
	for _, p := range files {
		if p == sourceRel || strings.HasPrefix(p, sourceRel+"/") {
			under = append(under, p)
		}
	}
	return under
}

func listLiveFiles(root, sourceRel string, skip func(rel string) bool) ([]liveEntry, error) {
	var names []string
	if idx := syncFileIndex; idx != nil && idx.root == root {
		if !idx.loaded {
			all, err := gitListFiles(root, "")
			if err != nil {
				return nil, err
			}
			idx.files, idx.loaded = all, true
		}
		names = listedUnder(idx.files, sourceRel)
	} else {
		var err error
		if names, err = gitListFiles(root, sourceRel); err != nil {
			return nil, err
		}
	}
	var live []liveEntry
	for _, p := range names {
		if skip != nil && skip(p) {
			continue
		}
		src := filepath.Join(root, filepath.FromSlash(p))
		if _, err := os.Stat(src); err == nil {
			live = append(live, liveEntry{rel: p, src: src})
		}
	}
	return live, nil
}

func loadDesiredFromLive(live []liveEntry, prefix string, rewriteReadmes bool, skipRel func(rel string) bool) (map[string]desiredFile, int, error) {
	desired := make(map[string]desiredFile, len(live))
	rewritten := 0
	for _, entry := range live {
		relFromSource := strings.TrimPrefix(entry.rel, prefix)
		if skipRel != nil && skipRel(relFromSource) {
			continue
		}
		info, err := os.Stat(entry.src)
		if err != nil {
			return nil, 0, err
		}
		data, err := os.ReadFile(entry.src)
		if err != nil {
			return nil, 0, err
		}
		if rewriteReadmes && pathpkg.Base(relFromSource) == "README.md" {
			before := string(data)
			after := Rewrite(before, pathpkg.Dir(relFromSource))
			if after != before {
				data = []byte(after)
				rewritten++
			}
		}
		desired[relFromSource] = desiredFile{
			data: data,
			perm: info.Mode().Perm(),
		}
	}
	return desired, rewritten, nil
}

func syncFile(dst string, want []byte, perm fs.FileMode) error {
	fi, err := os.Lstat(dst)
	existingRegular := false
	if err == nil {
		if fi.Mode().IsRegular() {
			existingRegular = true
			if fi.Size() == int64(len(want)) {
				if existing, rerr := os.ReadFile(dst); rerr == nil && bytes.Equal(existing, want) {
					if fi.Mode().Perm() == perm {
						return nil
					}
					return os.Chmod(dst, perm)
				}
			}
			if fi.Mode().Perm()&0o200 == 0 {
				if err := os.Chmod(dst, perm|0o200); err != nil {
					return err
				}
			}
		} else if fi.IsDir() {
			if err := os.RemoveAll(dst); err != nil {
				return err
			}
		} else {
			if err := os.Remove(dst); err != nil {
				return err
			}
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if !existingRegular {
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
	}
	if err := os.WriteFile(dst, want, perm); err != nil {
		return err
	}
	return os.Chmod(dst, perm)
}

func syncDir(dest string, desired map[string]desiredFile, preserve func(rel string) bool) error {
	desiredDirs := make(map[string]bool)
	for rel := range desired {
		for dir := pathpkg.Dir(rel); dir != "." && dir != "/"; dir = pathpkg.Dir(dir) {
			if desiredDirs[dir] {
				break
			}
			desiredDirs[dir] = true
		}
	}

	destExistsAsDir := false
	if fi, err := os.Lstat(dest); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			if err := os.Remove(dest); err != nil {
				return err
			}
		} else {
			destExistsAsDir = true
		}
	} else if !os.IsNotExist(err) {
		return err
	}

	if destExistsAsDir {
		type dirEntry struct {
			full string
			rel  string
		}
		var dirs []dirEntry
		err := filepath.WalkDir(dest, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if p == dest {
				return nil
			}
			rel, err := filepath.Rel(dest, p)
			if err != nil {
				return err
			}
			relSlash := filepath.ToSlash(rel)
			if preserve != nil && preserve(relSlash) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				if _, isFile := desired[relSlash]; isFile {
					if err := os.RemoveAll(p); err != nil {
						return err
					}
					return filepath.SkipDir
				}
				dirs = append(dirs, dirEntry{full: p, rel: relSlash})
				return nil
			}
			if _, ok := desired[relSlash]; !ok {
				if err := os.Remove(p); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}

		// Prune stale empty directories bottom-up.
		sort.Slice(dirs, func(i, j int) bool {
			return dirs[i].rel > dirs[j].rel
		})
		for _, d := range dirs {
			if desiredDirs[d.rel] {
				continue
			}
			entries, err := os.ReadDir(d.full)
			if err != nil {
				if os.IsNotExist(err) {
					continue
				}
				return err
			}
			if len(entries) == 0 {
				if err := os.Remove(d.full); err != nil && !os.IsNotExist(err) {
					return err
				}
			}
		}

		if len(desired) == 0 {
			entries, err := os.ReadDir(dest)
			if err == nil && len(entries) == 0 {
				if err := os.Remove(dest); err != nil && !os.IsNotExist(err) {
					return err
				}
			}
			return nil
		}
	}

	if len(desired) == 0 {
		return nil
	}
	if !destExistsAsDir {
		if err := os.MkdirAll(dest, 0o755); err != nil {
			return err
		}
	}

	rels := make([]string, 0, len(desired))
	for rel := range desired {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	for _, rel := range rels {
		want := desired[rel]
		dst := filepath.Join(dest, filepath.FromSlash(rel))
		if err := syncFile(dst, want.data, want.perm); err != nil {
			return err
		}
	}
	return nil
}

// MirrorLoopAdapter mirrors the tools/tillr-loop module (except README.md, owned by pack-docs) into the pack.
func MirrorLoopAdapter(root string, stdout io.Writer) error {
	sourceRel := "tools/" + LoopModule
	dest := filepath.Join(root, filepath.FromSlash(MirrorRoot), LoopModule)
	if err := CheckDestination(root, dest); err != nil {
		return err
	}

	readmePath := sourceRel + "/README.md"
	live, err := listLiveFiles(root, sourceRel, func(rel string) bool {
		return rel == readmePath
	})
	if err != nil {
		return err
	}

	desired, _, err := loadDesiredFromLive(live, sourceRel+"/", false, IsMirrorExcluded)
	if err != nil {
		return err
	}
	if err := syncDir(dest, desired, func(rel string) bool {
		return rel == "README.md"
	}); err != nil {
		return err
	}
	if len(desired) == 0 {
		return nil
	}
	if stdout != nil {
		relDst, _ := filepath.Rel(root, dest)
		fmt.Fprintf(stdout, "pack-sync: mirrored %s -> %s\n", sourceRel, filepath.ToSlash(relDst))
	}
	return nil
}

// MirrorModule mirrors one tools/<module> directory into the pack.
func MirrorModule(root, module string, stdout io.Writer) error {
	sourceRel := "tools/" + module
	dest := filepath.Join(root, filepath.FromSlash(MirrorRoot), module)
	if err := CheckDestination(root, dest); err != nil {
		return err
	}

	live, err := listLiveFiles(root, sourceRel, nil)
	if err != nil {
		return err
	}

	var wantWebDigest string
	var preserve func(rel string) bool
	needWebBuild := false
	if len(live) > 0 && module == "tillr-view" && hasWebSource(root) {
		var derr error
		wantWebDigest, derr = ComputeWebSourceDigest(root)
		if derr != nil {
			return derr
		}
		if existingDistMatches(dest, wantWebDigest) {
			preserve = func(rel string) bool {
				return rel == WebDistRel || strings.HasPrefix(rel, WebDistRel+"/")
			}
		} else {
			needWebBuild = true
		}
	}

	desired, rewritten, err := loadDesiredFromLive(live, sourceRel+"/", true, func(rel string) bool {
		return IsMirrorExcluded(rel) || (preserve != nil && preserve(rel))
	})
	if err != nil {
		return err
	}

	if wantWebDigest != "" {
		if needWebBuild {
			if err := buildWebDistIntoDesired(root, dest, wantWebDigest, desired, stdout); err != nil {
				return err
			}
		} else {
			desired[WebDistDigestRel] = desiredFile{
				data: []byte(wantWebDigest + "\n"),
				perm: 0o644,
			}
		}
	}

	if err := syncDir(dest, desired, preserve); err != nil {
		return err
	}
	if len(desired) == 0 {
		return nil
	}
	if stdout != nil {
		fmt.Fprintf(stdout, "pack-mirror-links: rewrote %d README(s) under %s\n", rewritten, dest)
		relDst, _ := filepath.Rel(root, dest)
		fmt.Fprintf(stdout, "pack-sync: mirrored %s -> %s\n", sourceRel, filepath.ToSlash(relDst))
	}
	return nil
}

// IsGeneratedWebDistPath reports whether a path relative to tillr-view/ belongs to the
// generated observatory front-end bundle or its source-digest stamp.
func IsGeneratedWebDistPath(rel string) bool {
	p := strings.TrimPrefix(filepath.ToSlash(rel), "./")
	return p == WebDistDigestRel || p == WebDistRel || strings.HasPrefix(p, WebDistRel+"/")
}

// IsWebBuildInput reports whether a path relative to tools/tillr-view/web/ contributes to
// the built observatory front end.
func IsWebBuildInput(rel string) bool {
	p := strings.TrimPrefix(filepath.ToSlash(rel), "./")
	switch p {
	case "index.html", "package.json", "package-lock.json", "tsconfig.json", "vite.config.ts":
		return true
	}
	return strings.HasPrefix(p, "src/")
}

func hasWebSource(root string) bool {
	fi, err := os.Stat(filepath.Join(root, filepath.FromSlash(WebSourceDir), "package.json"))
	return err == nil && fi.Mode().IsRegular()
}

// ComputeWebSourceDigest computes the deterministic SHA-256 digest ("sha256:<64-hex>")
// over sorted (relative_path, sha256(file_bytes)) entries of the observatory front-end
// build inputs under tools/tillr-view/web/.
func ComputeWebSourceDigest(root string) (string, error) {
	cmd := exec.Command("git", "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", WebSourceDir)
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("list observatory web sources under %s: %w", root, err)
	}
	type entry struct {
		rel    string
		digest string
	}
	prefix := WebSourceDir + "/"
	var candidates []struct {
		rel  string
		full string
	}
	for _, raw := range bytes.Split(out, []byte{0}) {
		if len(raw) == 0 {
			continue
		}
		repoRel := string(raw)
		rel := strings.TrimPrefix(repoRel, prefix)
		if !IsWebBuildInput(rel) {
			continue
		}
		candidates = append(candidates, struct {
			rel  string
			full string
		}{rel: rel, full: filepath.Join(root, filepath.FromSlash(repoRel))})
	}
	results := make([]entry, len(candidates))
	keep := make([]bool, len(candidates))
	errs := make([]error, len(candidates))
	if len(candidates) > 0 {
		workers := min(len(candidates), 16)
		var next atomic.Int64
		var wg sync.WaitGroup
		wg.Add(workers)
		for range workers {
			go func() {
				defer wg.Done()
				for {
					i := int(next.Add(1) - 1)
					if i >= len(candidates) {
						return
					}
					c := candidates[i]
					info, err := os.Stat(c.full)
					if err != nil || !info.Mode().IsRegular() {
						continue
					}
					data, err := os.ReadFile(c.full)
					if err != nil {
						errs[i] = fmt.Errorf("read observatory web source %s: %w", prefix+c.rel, err)
						return
					}
					sum := sha256.Sum256(data)
					results[i] = entry{
						rel:    c.rel,
						digest: hex.EncodeToString(sum[:]),
					}
					keep[i] = true
				}
			}()
		}
		wg.Wait()
	}
	for _, err := range errs {
		if err != nil {
			return "", err
		}
	}
	entries := make([]entry, 0, len(candidates))
	for i, ok := range keep {
		if ok {
			entries = append(entries, results[i])
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].rel < entries[j].rel
	})
	h := sha256.New()
	for _, e := range entries {
		fmt.Fprintf(h, "%s\x00%s\n", e.rel, e.digest)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

func existingDistMatches(dest, wantDigest string) bool {
	indexPath := filepath.Join(dest, filepath.FromSlash(WebDistRel), "index.html")
	if fi, err := os.Stat(indexPath); err != nil || !fi.Mode().IsRegular() {
		return false
	}
	raw, err := os.ReadFile(filepath.Join(dest, filepath.FromSlash(WebDistDigestRel)))
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(raw)) == wantDigest
}

func ensureWebModules(webDir string, stdout io.Writer) error {
	if _, err := exec.LookPath("node"); err != nil {
		return fmt.Errorf("building observatory front end requires node on PATH: %w", err)
	}
	if _, err := exec.LookPath("npm"); err != nil {
		return fmt.Errorf("building observatory front end requires npm on PATH: %w", err)
	}
	platCmd := exec.Command("node", "-p",
		`process.platform + "-" + process.arch + (process.platform === "linux" ? (process.report.getReport().header.glibcVersionRuntime ? "-gnu" : "-musl") : "")`,
	)
	platCmd.Env = append(os.Environ(), "NODE_DISABLE_COMPILE_CACHE=1")
	platOut, _ := platCmd.Output()
	platform := strings.TrimSpace(string(platOut))

	nmDir := filepath.Join(webDir, "node_modules")
	lockSrc := filepath.Join(webDir, "package-lock.json")
	lockInstalled := filepath.Join(nmDir, ".package-lock.json")
	stamp := filepath.Join(nmDir, ".tillr-platform")

	needCI := false
	if fi, err := os.Stat(nmDir); err != nil || !fi.IsDir() {
		needCI = true
	} else if srcInfo, err := os.Stat(lockSrc); err == nil {
		if dstInfo, derr := os.Stat(lockInstalled); derr != nil || srcInfo.ModTime().After(dstInfo.ModTime()) {
			needCI = true
		}
	}
	if !needCI && platform != "" {
		raw, err := os.ReadFile(stamp)
		if err != nil || strings.TrimSpace(string(raw)) != platform {
			needCI = true
		}
	}
	if !needCI {
		return nil
	}
	cmd := exec.Command("npm", "--prefix", webDir, "ci", "--no-audit", "--no-fund")
	cmd.Env = append(os.Environ(), "NODE_DISABLE_COMPILE_CACHE=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("npm ci in %s failed: %w\n%s", webDir, err, strings.TrimSpace(string(out)))
	}
	if platform != "" {
		_ = os.WriteFile(stamp, []byte(platform+"\n"), 0o644)
	}
	if stdout != nil {
		fmt.Fprintf(stdout, "pack-sync: installed observatory web dependencies in %s\n", webDir)
	}
	return nil
}

func buildWebDistIntoDesired(root, dest, wantDigest string, desired map[string]desiredFile, stdout io.Writer) error {
	webDir := filepath.Join(root, filepath.FromSlash(WebSourceDir))
	if err := ensureWebModules(webDir, stdout); err != nil {
		return err
	}
	cmd := exec.Command("npm", "--prefix", webDir, "run", "build")
	cmd.Env = append(os.Environ(), "TILLR_VIEW_PAGE_BUILD="+wantDigest, "NODE_DISABLE_COMPILE_CACHE=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("npm run build in %s failed: %w\n%s", webDir, err, strings.TrimSpace(string(out)))
	}
	srcDist := filepath.Join(webDir, "dist")
	if fi, err := os.Stat(filepath.Join(srcDist, "index.html")); err != nil || !fi.Mode().IsRegular() {
		return fmt.Errorf("observatory front-end build produced no %s", filepath.Join(srcDist, "index.html"))
	}
	err := filepath.WalkDir(srcDist, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(srcDist, p)
		if err != nil {
			return err
		}
		info, err := os.Stat(p)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		desired[pathpkg.Join(WebDistRel, filepath.ToSlash(rel))] = desiredFile{
			data: data,
			perm: info.Mode().Perm(),
		}
		return nil
	})
	if err != nil {
		return err
	}
	desired[WebDistDigestRel] = desiredFile{
		data: []byte(wantDigest + "\n"),
		perm: 0o644,
	}
	if stdout != nil {
		dstDist := filepath.Join(dest, filepath.FromSlash(WebDistRel))
		relDst, _ := filepath.Rel(root, dstDist)
		fmt.Fprintf(stdout, "pack-sync: built observatory front end -> %s\n", filepath.ToSlash(relDst))
	}
	return nil
}

// MirrorWorkflows mirrors config/tillr/workflows into the pack's workflows directory.
func MirrorWorkflows(root string, stdout io.Writer) error {
	dest := filepath.Join(root, filepath.FromSlash(MirrorRoot), WorkflowsMount)
	if err := CheckDestination(root, dest); err != nil {
		return err
	}

	live, err := listLiveFiles(root, WorkflowsDir, nil)
	if err != nil {
		return err
	}

	desired, _, err := loadDesiredFromLive(live, WorkflowsDir+"/", false, nil)
	if err != nil {
		return err
	}
	if err := syncDir(dest, desired, nil); err != nil {
		return err
	}
	if len(desired) == 0 {
		return nil
	}
	if stdout != nil {
		relDst, _ := filepath.Rel(root, dest)
		fmt.Fprintf(stdout, "pack-sync: mirrored %s -> %s\n", WorkflowsDir, filepath.ToSlash(relDst))
	}
	return nil
}

func isShipped(module string) bool {
	if module == LoopModule || module == WorkflowsMount || module == StatemapModule {
		return true
	}
	for _, m := range Shipped {
		if m == module {
			return true
		}
	}
	return false
}

// SupportFileLogicalPath maps a repo-relative path to its install-root-relative
// logical support-file path, returning ("", false) when the path is not a
// runtime support file.
func SupportFileLogicalPath(repoRel string) (string, bool) {
	p := strings.TrimPrefix(filepath.ToSlash(repoRel), "./")
	if p == "" || BuildOutputRe.MatchString(p) {
		return "", false
	}
	if rest, ok := strings.CutPrefix(p, "tools/tillr-run/backends/"); ok {
		if rest == "" || rest == "README.md" || strings.HasSuffix(rest, "/README.md") {
			return "", false
		}
		if strings.HasPrefix(rest, "testdata/") || strings.Contains(rest, "/testdata/") {
			return "", false
		}
		return "tillr-run/backends/" + rest, true
	}
	if rest, ok := strings.CutPrefix(p, "tools/tillr-run/shims/"); ok {
		if rest == "" || strings.HasSuffix(rest, ".go") || rest == "README.md" || strings.HasSuffix(rest, "/README.md") {
			return "", false
		}
		if strings.HasPrefix(rest, "testdata/") || strings.Contains(rest, "/testdata/") {
			return "", false
		}
		return "tillr-run/shims/" + rest, true
	}
	if p == "tools/tillr-trace/bash-shim.sh" {
		return "tillr-trace/bash-shim.sh", true
	}
	if rest, ok := strings.CutPrefix(p, "tools/tillr-gate/"); ok {
		if rest != "" && !strings.Contains(rest, "/") && strings.HasSuffix(rest, ".py") && !strings.HasSuffix(rest, ".test.py") {
			return "tillr-gate/" + rest, true
		}
		return "", false
	}
	if rest, ok := strings.CutPrefix(p, WorkflowsDir+"/"); ok {
		if rest != "" && !strings.Contains(rest, "/") && strings.HasSuffix(rest, ".json") {
			return WorkflowsMount + "/" + rest, true
		}
		return "", false
	}
	return "", false
}

// IsSupportFile reports whether a repo-relative path is a runtime support file
// included in SupportRevision.
func IsSupportFile(repoRel string) bool {
	_, ok := SupportFileLogicalPath(repoRel)
	return ok
}

// ComputeSupportRevision computes the deterministic SHA-256 digest
// ("sha256:<64-hex>") over sorted (logical_path, sha256(file_bytes)) entries of
// tillr's runtime support files under root.
func ComputeSupportRevision(root string) (string, error) {
	candidates, err := listSupportCandidates(root)
	if err != nil {
		return "", err
	}
	type entry struct {
		logical string
		digest  string
	}
	results := make([]entry, len(candidates))
	keep := make([]bool, len(candidates))
	errs := make([]error, len(candidates))
	if len(candidates) > 0 {
		workers := min(len(candidates), 16)
		var next atomic.Int64
		var wg sync.WaitGroup
		wg.Add(workers)
		for range workers {
			go func() {
				defer wg.Done()
				for {
					i := int(next.Add(1) - 1)
					if i >= len(candidates) {
						return
					}
					c := candidates[i]
					info, err := os.Stat(c.full)
					if err != nil || !info.Mode().IsRegular() {
						continue
					}
					data, err := os.ReadFile(c.full)
					if err != nil {
						errs[i] = fmt.Errorf("read support file %s: %w", c.repoRel, err)
						return
					}
					sum := sha256.Sum256(data)
					results[i] = entry{
						logical: c.logical,
						digest:  hex.EncodeToString(sum[:]),
					}
					keep[i] = true
				}
			}()
		}
		wg.Wait()
	}
	for _, err := range errs {
		if err != nil {
			return "", err
		}
	}
	entries := make([]entry, 0, len(candidates))
	for i, ok := range keep {
		if ok {
			entries = append(entries, results[i])
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].logical < entries[j].logical
	})

	h := sha256.New()
	for _, e := range entries {
		fmt.Fprintf(h, "%s\x00%s\n", e.logical, e.digest)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

// supportCandidate is a tracked or untracked support file: its install-root-relative
// logical path and the absolute path it is read from.
type supportCandidate struct {
	repoRel string
	logical string
	full    string
}

// listSupportCandidates lists the runtime support files under root in git's order.
func listSupportCandidates(root string) ([]supportCandidate, error) {
	cmd := exec.Command(
		"git", "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--",
		"tools/tillr-run/backends",
		"tools/tillr-run/shims",
		"tools/tillr-trace/bash-shim.sh",
		"tools/tillr-gate",
		WorkflowsDir,
	)
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("list support files under %s: %w", root, err)
	}
	var candidates []supportCandidate
	for _, raw := range bytes.Split(out, []byte{0}) {
		if len(raw) == 0 {
			continue
		}
		repoRel := string(raw)
		logical, ok := SupportFileLogicalPath(repoRel)
		if !ok {
			continue
		}
		candidates = append(candidates, supportCandidate{repoRel: repoRel, logical: logical, full: filepath.Join(root, filepath.FromSlash(repoRel))})
	}
	return candidates, nil
}

// WriteSupportRevision computes SupportRevision for root and writes it to
// tools/tillr/buildstamp/support-revision.
func WriteSupportRevision(root string) (string, error) {
	rev, err := ComputeSupportRevision(root)
	if err != nil {
		return "", err
	}
	dst := filepath.Join(root, filepath.FromSlash(SupportRevisionRelPath))
	if err := syncFile(dst, []byte(rev+"\n"), 0o644); err != nil {
		return "", err
	}
	return rev, nil
}

// BuildSupportArchive returns the deterministic gzip tar of root's runtime support files
// plus tillr/buildstamp/support-revision, which names them. Entries are sorted by logical
// path, carry a fixed mtime and owner, and keep the executable bit of each file on disk.
// Embedding it lets a binary self-extract a support root whose revision matches its own.
func BuildSupportArchive(root string) ([]byte, error) {
	rev, err := ComputeSupportRevision(root)
	if err != nil {
		return nil, err
	}
	candidates, err := listSupportCandidates(root)
	if err != nil {
		return nil, err
	}
	type member struct {
		name string
		mode int64
		data []byte
	}
	members := []member{{
		name: SupportRevisionBuildstampRelPath,
		mode: 0o644,
		data: []byte(rev + "\n"),
	}}
	for _, c := range candidates {
		info, err := os.Stat(c.full)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		data, err := os.ReadFile(c.full)
		if err != nil {
			return nil, fmt.Errorf("read support file %s: %w", c.repoRel, err)
		}
		mode := int64(0o644)
		if info.Mode().Perm()&0o111 != 0 {
			mode = 0o755
		}
		members = append(members, member{name: c.logical, mode: mode, data: data})
	}
	sort.Slice(members, func(i, j int) bool { return members[i].name < members[j].name })

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, m := range members {
		hdr := &tar.Header{
			Name:    m.name,
			Mode:    m.mode,
			Size:    int64(len(m.data)),
			ModTime: time.Unix(0, 0),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, fmt.Errorf("archive %s: %w", m.name, err)
		}
		if _, err := tw.Write(m.data); err != nil {
			return nil, fmt.Errorf("archive %s: %w", m.name, err)
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// WriteSupportArchive writes BuildSupportArchive(root) to SupportArchiveRelPath.
func WriteSupportArchive(root string) error {
	data, err := BuildSupportArchive(root)
	if err != nil {
		return err
	}
	return syncFile(filepath.Join(root, filepath.FromSlash(SupportArchiveRelPath)), data, 0o644)
}

// MirrorStatemap mirrors tools/statemap into both yolo-packs/statemap/files/local/share/statemap
// and yolo-packs/tillr/files/local/share/tillr/statemap, and syncs the shared statemap skill.
func MirrorStatemap(root string, stdout io.Writer) error {
	sourceRel := "tools/" + StatemapModule
	live, err := listLiveFiles(root, sourceRel, nil)
	if err != nil {
		return err
	}

	desired, rewritten, err := loadDesiredFromLive(live, sourceRel+"/", true, IsMirrorExcluded)
	if err != nil {
		return err
	}

	dests := []string{
		filepath.Join(root, filepath.FromSlash(StatemapMirrorRoot)),
		filepath.Join(root, filepath.FromSlash(MirrorRoot), StatemapModule),
	}
	for _, dest := range dests {
		if err := CheckDestination(root, dest); err != nil {
			return err
		}
		if err := syncDir(dest, desired, nil); err != nil {
			return err
		}
		if len(desired) == 0 {
			continue
		}
		if stdout != nil {
			fmt.Fprintf(stdout, "pack-mirror-links: rewrote %d README(s) under %s\n", rewritten, dest)
			relDst, _ := filepath.Rel(root, dest)
			fmt.Fprintf(stdout, "pack-sync: mirrored %s -> %s\n", sourceRel, filepath.ToSlash(relDst))
		}
	}

	skillSrc := filepath.Join(root, filepath.FromSlash(StatemapSkillSrc))
	if fi, err := os.Stat(skillSrc); err == nil && fi.Mode().IsRegular() {
		skillDst := filepath.Join(root, filepath.FromSlash(TillrStatemapSkillDst))
		if err := CheckDestination(root, skillDst); err != nil {
			return err
		}
		data, err := os.ReadFile(skillSrc)
		if err != nil {
			return err
		}
		if err := syncFile(skillDst, data, fi.Mode().Perm()); err != nil {
			return err
		}
		if stdout != nil {
			fmt.Fprintf(stdout, "pack-sync: synced %s -> %s\n", StatemapSkillSrc, TillrStatemapSkillDst)
		}
	}
	return nil
}

// Sync mirrors the requested modules (or all shipped modules if none specified) under root.
func Sync(root string, modules []string, stdout, stderr io.Writer) int {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		fmt.Fprintf(stderr, "pack-sync: %v\n", err)
		return 1
	}
	if resolved, err := filepath.EvalSymlinks(absRoot); err == nil {
		absRoot = resolved
	}
	syncFileIndex = &fileIndex{root: absRoot}
	defer func() { syncFileIndex = nil }()

	if len(modules) == 0 {
		modules = append(append([]string(nil), Shipped...), LoopModule, WorkflowsMount, StatemapModule)
	}
	for _, m := range modules {
		if !isShipped(m) {
			fmt.Fprintf(stderr, "pack-sync: unknown module: %s\n", m)
			return 2
		}
	}
	for _, m := range modules {
		var err error
		switch m {
		case LoopModule:
			err = MirrorLoopAdapter(absRoot, stdout)
		case WorkflowsMount:
			err = MirrorWorkflows(absRoot, stdout)
		case StatemapModule:
			err = MirrorStatemap(absRoot, stdout)
		default:
			if m == "tillr" {
				if _, revErr := WriteSupportRevision(absRoot); revErr != nil {
					fmt.Fprintf(stderr, "pack-sync: %v\n", revErr)
					return 1
				}
				if archErr := WriteSupportArchive(absRoot); archErr != nil {
					fmt.Fprintf(stderr, "pack-sync: %v\n", archErr)
					return 1
				}
			}
			err = MirrorModule(absRoot, m, stdout)
		}
		if err != nil {
			fmt.Fprintf(stderr, "pack-sync: %v\n", err)
			return 1
		}
	}
	return 0
}

// Main is the CLI entrypoint for pack-mirror and pack-mirror-links.
// args should be os.Args[1:].
func Main(args []string, stdout, stderr io.Writer) int {
	if len(args) >= 2 && args[0] == "--sync" {
		return Sync(args[1], args[2:], stdout, stderr)
	}
	if len(args) != 1 || args[0] == "--sync" {
		fmt.Fprint(stderr, usageText)
		return 2
	}
	if err := RewriteReadmes(args[0], stdout); err != nil {
		fmt.Fprintf(stderr, "pack-mirror-links: %v\n", err)
		return 1
	}
	return 0
}
