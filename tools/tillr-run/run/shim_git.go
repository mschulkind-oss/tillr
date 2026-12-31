package run

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ShimGitMain is the multi-call entry point when tillr-run is invoked as the `git` lane shim.
// It mirrors tools/tillr-run/shims/lib/git.sh and shim-lib.sh in compiled Go so fast-path
// and temp-repo git invocations avoid POSIX shell and `git rev-parse` subprocess overhead.
func ShimGitMain(args []string) int {
	cfg := loadShimGitConfig()
	if code, blocked := checkShimHandoff(cfg.shimBin, "git"); blocked {
		return code
	}

	if cfg.hooksScope(args) {
		if code, refused := cfg.checkHooks(args); refused {
			return code
		}
	}
	if code, refused := cfg.checkMechanic(args); refused {
		return code
	}

	if cfg.access == AccessReadOnly {
		if cfg.repoCommonDir == "" {
			return cfg.forward(args)
		}
		scan := scanGitArgs(args)
		if scan.sub == "" || isAlwaysAllowedReadOnlyGitSub(scan.sub) {
			return cfg.forward(args)
		}
		realGit, ok := shimResolveGit(cfg.shimBin)
		if !ok {
			return cfg.forwardMissing()
		}
		live := cfg.isInvocationLive(scan, realGit)
		if scan.sub == "init" && cfg.initOutsideLive(scan.global, scan.rest) {
			live = false
		}
		if !live && (scan.sub == "push" || scan.sub == "receive-pack") {
			if cfg.destLive(scan.sub, scan.rest, realGit, scan) {
				live = true
			}
		}
		if !live {
			return cfg.forwardWith(realGit, args)
		}
		if rule, why, remedy, hit, refused := cfg.judgeReadOnly(scan); refused {
			return cfg.refuse(rule, why, remedy, hit, args)
		}
		return cfg.forwardWith(realGit, args)
	}

	if cfg.repoCommonDir == "" {
		return cfg.forward(args)
	}

	scan := scanGitArgs(args)
	primaryMutation := cfg.isPrimaryCheckoutMutation(scan)
	if !primaryMutation && (!cfg.gitLanding || !isLandingGuardedGitSub(scan.sub)) {
		return cfg.forward(args)
	}

	realGit, ok := shimResolveGit(cfg.shimBin)
	if !ok {
		return cfg.forwardMissing()
	}
	live := cfg.isInvocationLive(scan, realGit)
	if !live && (scan.sub == "push" || scan.sub == "receive-pack") {
		if cfg.destLive(scan.sub, scan.rest, realGit, scan) {
			live = true
		}
	}
	if !live {
		return cfg.forwardWith(realGit, args)
	}
	if primaryMutation && cfg.targetsPrimaryCheckout(scan, realGit) {
		return cfg.guard("primary-checkout",
			"git "+scan.sub+" targets the primary repository checkout outside the worker's lane worktree",
			"run git "+scan.sub+" from the worker's lane worktree $TILLR_TARGET_DIR, never from $TILLR_REPO_ROOT",
			cfg.repoRoot, args, realGit)
	}
	if !cfg.gitLanding {
		return cfg.forwardWith(realGit, args)
	}
	if rule, why, remedy, hit, refused := cfg.judgeLanding(scan, realGit); refused {
		return cfg.guard(rule, why, remedy, hit, args, realGit)
	}
	return cfg.forwardWith(realGit, args)
}

type shimGitConfig struct {
	shimDir       string
	shimBin       string
	shimLog       string
	repoCommonDir string
	repoRoot      string
	targetDir     string
	scratchDir    string
	laneBranch    string
	goalBase      string
	runID         string
	laneID        string
	itemID        string
	access        string
	nodeID        string
	seat          string
	gitLanding    bool
}

func loadShimGitConfig() shimGitConfig {
	shimDir := ""
	if len(os.Args) > 0 && os.Args[0] != "" {
		if strings.ContainsRune(os.Args[0], filepath.Separator) {
			if abs, err := filepath.Abs(os.Args[0]); err == nil {
				shimDir = canonicalPath(filepath.Dir(filepath.Dir(abs)))
			}
		} else {
			base := filepath.Base(os.Args[0])
			for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
				if dir == "" {
					dir = "."
				}
				if !isLaneShimDirCheck(dir) {
					continue
				}
				if _, err := os.Stat(filepath.Join(dir, base)); err == nil {
					shimDir = canonicalPath(filepath.Dir(dir))
					break
				}
			}
		}
	}
	if shimDir == "" {
		if v := os.Getenv("TILLR_SHIM_DIR"); v != "" {
			shimDir = canonicalPath(v)
		} else if b := os.Getenv("TILLR_SHIM_BIN"); b != "" {
			shimDir = canonicalPath(filepath.Dir(b))
		}
	}

	pinned := map[string]string{}
	cfgPath := ""
	if shimDir != "" {
		cand := filepath.Join(shimDir, laneShimsConfig)
		if st, err := os.Stat(cand); err == nil && !st.IsDir() {
			cfgPath = cand
		}
	}
	if cfgPath == "" {
		if p := os.Getenv("TILLR_SHIM_CONFIG"); p != "" {
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				cfgPath = p
			}
		}
	}
	if cfgPath != "" {
		if raw, err := os.ReadFile(cfgPath); err == nil {
			pinned = parseShimConfigEnv(string(raw))
		}
	}

	get := func(key string) string {
		if v, ok := pinned[key]; ok {
			return v
		}
		return os.Getenv(key)
	}

	if v := get("TILLR_SHIM_DIR"); v != "" {
		shimDir = v
	}
	shimBin := get("TILLR_SHIM_BIN")
	if shimBin == "" && shimDir != "" {
		shimBin = filepath.Join(shimDir, laneShimsBinName)
	}
	shimLog := get("TILLR_SHIM_LOG")
	if shimLog == "" {
		if traceDir := get("TILLR_TRACE_DIR"); traceDir != "" {
			shimLog = filepath.Join(traceDir, shimRefusalLogName)
		} else if shimDir != "" {
			shimLog = filepath.Join(filepath.Dir(shimDir), shimRefusalLogName)
		}
	}

	return shimGitConfig{
		shimDir:       shimDir,
		shimBin:       shimBin,
		shimLog:       shimLog,
		repoCommonDir: get("TILLR_REPO_COMMON_DIR"),
		repoRoot:      get("TILLR_REPO_ROOT"),
		targetDir:     get("TILLR_TARGET_DIR"),
		scratchDir:    get("TILLR_SCRATCH_DIR"),
		laneBranch:    get("TILLR_LANE_BRANCH"),
		goalBase:      get("TILLR_GOAL_BASE"),
		runID:         get("TILLR_RUN_ID"),
		laneID:        get("TILLR_LANE_ID"),
		itemID:        get("TILLR_ITEM_ID"),
		access:        get("TILLR_ACCESS"),
		nodeID:        get("TILLR_NODE_ID"),
		seat:          get("TILLR_SEAT"),
		gitLanding:    get("TILLR_GIT_LANDING") == "1",
	}
}

func parseShimConfigEnv(raw string) map[string]string {
	out := make(map[string]string)
	i := 0
	n := len(raw)
	for i < n {
		// Skip whitespace and comments.
		if raw[i] == ' ' || raw[i] == '\t' || raw[i] == '\r' || raw[i] == '\n' {
			i++
			continue
		}
		if raw[i] == '#' {
			nl := strings.IndexByte(raw[i:], '\n')
			if nl < 0 {
				break
			}
			i += nl + 1
			continue
		}
		if strings.HasPrefix(raw[i:], "export ") {
			i += len("export ")
		}
		eq := strings.IndexByte(raw[i:], '=')
		if eq < 0 {
			break
		}
		key := strings.TrimSpace(raw[i : i+eq])
		i += eq + 1
		if i < n && raw[i] == '\'' {
			i++
			var val strings.Builder
			for i < n {
				if raw[i] == '\'' {
					if strings.HasPrefix(raw[i:], `'\''`) {
						val.WriteByte('\'')
						i += 4
						continue
					}
					i++
					break
				}
				val.WriteByte(raw[i])
				i++
			}
			out[key] = val.String()
		} else {
			nl := strings.IndexByte(raw[i:], '\n')
			if nl < 0 {
				out[key] = strings.TrimSpace(raw[i:])
				break
			}
			out[key] = strings.TrimSpace(raw[i : i+nl])
			i += nl + 1
		}
	}
	return out
}

func checkShimHandoff(shimBin, tool string) (int, bool) {
	handoff := os.Getenv("TILLR_SHIM_HANDOFF")
	if handoff == "" || shimBin == "" {
		return 0, false
	}
	pidPrefix := strconv.Itoa(os.Getpid()) + "|"
	if !strings.HasPrefix(handoff, pidPrefix) {
		return 0, false
	}
	self := filepath.Join(shimBin, tool)
	for _, entry := range strings.Split(handoff, "\n") {
		if entry == "" {
			continue
		}
		p1 := strings.IndexByte(entry, '|')
		if p1 < 0 {
			continue
		}
		rest := entry[p1+1:]
		p2 := strings.IndexByte(rest, '|')
		if p2 < 0 {
			continue
		}
		shim := rest[:p2]
		prog := rest[p2+1:]
		if shim == self {
			fmt.Fprintf(os.Stderr, "tillr-shim (%s): entered twice in one call chain: shim %s handed off to %s, which ran the shim again\n",
				tool, shim, prog)
			fmt.Fprintf(os.Stderr, "  Remedy: a program placed ahead of the shim on PATH must run the next tool behind the shim, not the shim itself.\n")
			return 1, true
		}
	}
	return 0, false
}

func isLaneShimDirCheck(dir string) bool {
	if _, err := os.Stat(filepath.Join(dir, "..", "lib", "shim-lib.sh")); err != nil {
		return false
	}
	if _, err := os.Stat(filepath.Join(dir, "..", laneShimsConfig)); err == nil {
		return true
	}
	if _, err := os.Stat(filepath.Join(dir, "..", laneShimsReadyName)); err == nil {
		return true
	}
	return false
}

func isMiseInactive(cand, tool string) bool {
	fi, err := os.Lstat(cand)
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		return false
	}
	cur := cand
	var link string
	for n := 0; n < 20; n++ {
		fi, err := os.Lstat(cur)
		if err != nil || fi.Mode()&os.ModeSymlink == 0 {
			break
		}
		l, err := os.Readlink(cur)
		if err != nil {
			return false
		}
		link = l
		if link == "mise" || strings.HasSuffix(link, "/mise") {
			break
		}
		if filepath.IsAbs(link) {
			cur = link
		} else {
			cur = filepath.Join(filepath.Dir(cur), link)
		}
	}
	if link != "mise" && !strings.HasSuffix(link, "/mise") {
		return false
	}
	miseBin := ""
	if filepath.IsAbs(link) {
		if info, err := os.Stat(link); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			miseBin = link
		}
	} else {
		candMise := filepath.Join(filepath.Dir(cur), link)
		if info, err := os.Stat(candMise); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			miseBin = candMise
		}
	}
	if miseBin == "" {
		p, err := exec.LookPath("mise")
		if err != nil {
			return false
		}
		miseBin = p
	}
	return exec.Command(miseBin, "which", tool).Run() != nil
}

func shimResolveGit(shimBin string) (string, bool) {
	pathEnv := os.Getenv("PATH")
	cleanSelf := filepath.Clean(shimBin)
	seen := cleanSelf == "" || cleanSelf == "."
	if !seen {
		foundSelf := false
		for _, d := range filepath.SplitList(pathEnv) {
			if d == "" {
				d = "."
			}
			if filepath.Clean(d) == cleanSelf {
				foundSelf = true
				break
			}
		}
		seen = !foundSelf
	}
	for _, dir := range filepath.SplitList(pathEnv) {
		if dir == "" {
			dir = "."
		}
		if !seen {
			if filepath.Clean(dir) == cleanSelf {
				seen = true
			}
			continue
		}
		if isLaneShimDirCheck(dir) {
			continue
		}
		cand := filepath.Join(dir, "git")
		info, err := os.Stat(cand)
		if err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
			continue
		}
		if isMiseInactive(cand, "git") {
			continue
		}
		return cand, true
	}
	return "", false
}

func (c shimGitConfig) forwardMissing() int {
	fmt.Fprintf(os.Stderr, "tillr-shim (git/forward): no executable named git behind the shim on PATH\n")
	fmt.Fprintf(os.Stderr, "  Remedy: install git or put it on PATH.\n")
	return 1
}

func (c shimGitConfig) forward(args []string) int {
	realGit, ok := shimResolveGit(c.shimBin)
	if !ok {
		return c.forwardMissing()
	}
	return c.forwardWith(realGit, args)
}

func (c shimGitConfig) forwardWith(realGit string, args []string) int {
	hop := fmt.Sprintf("%d|%s|%s", os.Getpid(), filepath.Join(c.shimBin, "git"), realGit)
	pidPrefix := strconv.Itoa(os.Getpid()) + "|"
	cur := os.Getenv("TILLR_SHIM_HANDOFF")
	handoff := hop
	if strings.HasPrefix(cur, pidPrefix) {
		handoff = cur + "\n" + hop
	}
	env := append(withoutEnv(os.Environ(), "TILLR_SHIM_HANDOFF"), "TILLR_SHIM_HANDOFF="+handoff)
	argv := make([]string, 0, 1+len(args))
	argv = append(argv, realGit)
	argv = append(argv, args...)
	if err := syscall.Exec(realGit, argv, env); err != nil {
		fmt.Fprintf(os.Stderr, "tillr-shim (git/forward): exec %s: %v\n", realGit, err)
		return 1
	}
	return 0
}

type gitScanResult struct {
	global []string
	sub    string
	rest   []string
}

func scanGitArgs(args []string) gitScanResult {
	var res gitScanResult
	i := 0
	for i < len(args) {
		a := args[i]
		switch a {
		case "-C", "-c", "--git-dir", "--work-tree", "--namespace", "--super-prefix", "--config-env":
			if i+1 >= len(args) {
				return res
			}
			res.global = append(res.global, a, args[i+1])
			i += 2
		default:
			if strings.HasPrefix(a, "-") {
				res.global = append(res.global, a)
				i++
			} else {
				res.sub = a
				res.rest = args[i+1:]
				return res
			}
		}
	}
	return res
}

func isAlwaysAllowedReadOnlyGitSub(sub string) bool {
	switch sub {
	case "status", "log", "show", "diff", "rev-parse", "rev-list", "cat-file",
		"ls-files", "ls-tree", "merge-base", "describe", "shortlog", "blame",
		"grep", "for-each-ref", "show-ref", "name-rev", "check-ignore",
		"check-attr", "count-objects", "fsck", "verify-commit", "verify-tag",
		"version", "help":
		return true
	}
	return false
}

func isLandingGuardedGitSub(sub string) bool {
	switch sub {
	case "commit", "update-ref", "branch", "checkout", "switch", "reset", "worktree",
		"rebase", "pull", "receive-pack", "gc", "repack", "prune", "pack-refs",
		"fetch", "push":
		return true
	}
	return false
}

func shimStatIsDir(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

// isValidGitDir reports whether dir is a valid git directory, including linked worktree
// gitdirs (which hold HEAD and a commondir file pointing to the main .git/objects) and bare repos.
func isValidGitDir(dir string) bool {
	if dir == "" {
		return false
	}
	if _, err := os.Stat(filepath.Join(dir, "HEAD")); err != nil {
		return false
	}
	if shimStatIsDir(filepath.Join(dir, "objects")) {
		return true
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "commondir")); err == nil {
		if rel := strings.TrimSpace(string(raw)); rel != "" {
			common := rel
			if !filepath.IsAbs(common) {
				common = filepath.Join(dir, common)
			}
			if shimStatIsDir(filepath.Join(filepath.Clean(common), "objects")) {
				return true
			}
		}
	}
	return false
}

func commonDirFromGitDir(gitDir string) string {
	common := gitDir
	if raw, err := os.ReadFile(filepath.Join(gitDir, "commondir")); err == nil {
		if rel := strings.TrimSpace(string(raw)); rel != "" {
			if !filepath.IsAbs(rel) {
				rel = filepath.Join(gitDir, rel)
			}
			common = filepath.Clean(rel)
		}
	}
	return canonicalPath(common)
}

func resolveGitCommonDir(workDir, explicitGitDir string, env []string) string {
	if explicitGitDir != "" {
		gd := explicitGitDir
		if !filepath.IsAbs(gd) {
			gd = filepath.Join(workDir, gd)
		}
		gd = filepath.Clean(gd)
		if isValidGitDir(gd) {
			return commonDirFromGitDir(gd)
		}
		return ""
	}

	absWork, err := filepath.Abs(workDir)
	if err != nil {
		return ""
	}
	ceilings := parseCeilingDirs(env)
	cur := filepath.Clean(absWork)
	for {
		dotGit := filepath.Join(cur, ".git")
		if info, err := os.Stat(dotGit); err == nil {
			var gitDir string
			if info.IsDir() {
				gitDir = dotGit
			} else if info.Mode().IsRegular() {
				if raw, err := os.ReadFile(dotGit); err == nil {
					line := strings.TrimSpace(string(raw))
					if strings.HasPrefix(line, "gitdir:") {
						target := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
						if target != "" {
							if !filepath.IsAbs(target) {
								target = filepath.Join(cur, target)
							}
							gitDir = filepath.Clean(target)
						}
					}
				}
			}
			if isValidGitDir(gitDir) {
				return commonDirFromGitDir(gitDir)
			}
		}
		if cur == filepath.Clean(absWork) && isValidGitDir(cur) {
			return commonDirFromGitDir(cur)
		}
		parent := filepath.Dir(cur)
		if parent == cur || ceilings[parent] {
			break
		}
		if resolved, err := filepath.EvalSymlinks(parent); err == nil && ceilings[filepath.Clean(resolved)] {
			break
		}
		cur = parent
	}
	return ""
}

func effectiveCwdAndGitDir(global []string) (string, string) {
	cwd, err := os.Getwd()
	if err != nil {
		cwd = "."
	} else {
		cwd = canonicalPath(cwd)
	}
	gitDir := ""
	i := 0
	for i < len(global) {
		a := global[i]
		switch {
		case a == "-C":
			if i+1 < len(global) {
				d := global[i+1]
				if !filepath.IsAbs(d) {
					d = filepath.Join(cwd, d)
				}
				cwd = canonicalWithExistingPrefix(filepath.Clean(d))
				i += 2
				continue
			}
			i++
		case strings.HasPrefix(a, "-C"):
			d := a[2:]
			if !filepath.IsAbs(d) {
				d = filepath.Join(cwd, d)
			}
			cwd = canonicalWithExistingPrefix(filepath.Clean(d))
			i++
		case a == "--git-dir":
			if i+1 < len(global) {
				gitDir = global[i+1]
				i += 2
				continue
			}
			i++
		case strings.HasPrefix(a, "--git-dir="):
			gitDir = strings.TrimPrefix(a, "--git-dir=")
			i++
		case a == "-c" || a == "--work-tree" || a == "--namespace" || a == "--super-prefix" || a == "--config-env":
			i += 2
		default:
			i++
		}
	}
	if gitDir == "" {
		gitDir = os.Getenv("GIT_DIR")
	}
	return cwd, gitDir
}

func (c shimGitConfig) isInvocationLive(scan gitScanResult, _ string) bool {
	if c.repoCommonDir == "" {
		return false
	}
	cwd, gitDir := effectiveCwdAndGitDir(scan.global)
	common := resolveGitCommonDir(cwd, gitDir, os.Environ())
	return common != "" && common == c.repoCommonDir
}

func (c shimGitConfig) isPrimaryCheckoutMutation(scan gitScanResult) bool {
	if canonicalPath(c.targetDir) == canonicalPath(c.repoRoot) {
		return false
	}
	switch scan.sub {
	case "commit", "update-ref", "checkout", "switch", "reset",
		"merge", "cherry-pick", "revert", "rebase", "pull", "am",
		"stash", "restore", "clean":
		return true
	}
	return false
}

// targetsPrimaryCheckout reports whether the invocation uses the primary checkout's files or its git
// directory. Both count: `--git-dir=<primary>/.git` run from a lane has the lane as its top directory
// but moves the primary's HEAD, index and branch.
func (c shimGitConfig) targetsPrimaryCheckout(scan gitScanResult, realGit string) bool {
	if c.repoRoot == "" {
		return false
	}
	top, ok := c.runRealGit(realGit, scan.global, "rev-parse", "--show-toplevel")
	if ok && canonicalPath(top) == canonicalPath(c.repoRoot) {
		return true
	}
	gitDir, ok := c.runRealGit(realGit, scan.global, "rev-parse", "--absolute-git-dir")
	if !ok || gitDir == "" {
		return false
	}
	primary := c.primaryGitDir(realGit)
	return primary != "" && canonicalPath(gitDir) == canonicalPath(primary)
}

// primaryGitDir is the primary checkout's own git directory, found from its path alone: the caller's
// GIT_DIR family would otherwise answer for a different repository.
func (c shimGitConfig) primaryGitDir(realGit string) string {
	cmd := exec.Command(realGit, "-C", c.repoRoot, "rev-parse", "--absolute-git-dir")
	for _, kv := range os.Environ() {
		switch key, _, _ := strings.Cut(kv, "="); key {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR":
		default:
			cmd.Env = append(cmd.Env, kv)
		}
	}
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimRight(string(out), "\r\n")
}

func (c shimGitConfig) commonDirOf(dir string, scan gitScanResult, realGit string) string {
	if dir != "" {
		p := dir
		if !filepath.IsAbs(p) {
			cwd, _ := effectiveCwdAndGitDir(scan.global)
			p = filepath.Join(cwd, p)
		}
		return resolveGitCommonDir(p, "", os.Environ())
	}
	cwd, gitDir := effectiveCwdAndGitDir(scan.global)
	return resolveGitCommonDir(cwd, gitDir, os.Environ())
}

func (c shimGitConfig) runRealGit(realGit string, global []string, subArgs ...string) (string, bool) {
	argv := make([]string, 0, len(global)+len(subArgs))
	argv = append(argv, global...)
	argv = append(argv, subArgs...)
	cmd := exec.Command(realGit, argv...)
	out, err := cmd.Output()
	if err != nil {
		return "", false
	}
	return strings.TrimRight(string(out), "\r\n"), true
}

func (c shimGitConfig) destLive(sub string, rest []string, realGit string, scan gitScanResult) bool {
	for _, a := range rest {
		if strings.HasPrefix(a, "-") {
			continue
		}
		var destCommon string
		if sub == "receive-pack" {
			destCommon = c.commonDirOf(a, scan, realGit)
		} else {
			d := a
			if strings.HasPrefix(d, "file://") {
				d = strings.TrimPrefix(d, "file://")
			} else if !strings.HasPrefix(d, "/") && !strings.HasPrefix(d, "./") && !strings.HasPrefix(d, "../") && !strings.HasPrefix(d, "~") && d != "." {
				url, ok := c.runRealGit(realGit, scan.global, "remote", "get-url", d)
				if !ok {
					return false
				}
				d = strings.TrimPrefix(url, "file://")
				if !strings.HasPrefix(d, "/") && !strings.HasPrefix(d, "./") && !strings.HasPrefix(d, "../") {
					return false
				}
			}
			destCommon = c.commonDirOf(d, scan, realGit)
		}
		return destCommon != "" && destCommon == c.repoCommonDir
	}
	return false
}

func (c shimGitConfig) pathLive(p string) bool {
	return shimWithinPath(p, c.targetDir) || shimWithinPath(p, c.repoRoot) || shimWithinPath(p, c.repoCommonDir)
}

func shimWithinPath(p, root string) bool {
	if p == "" || root == "" {
		return false
	}
	p = filepath.Clean(p)
	root = filepath.Clean(root)
	return p == root || strings.HasPrefix(p, root+string(filepath.Separator))
}

func resolveTargetPath(base, raw string) string {
	if raw == "" {
		return base
	}
	p := raw
	if !filepath.IsAbs(p) {
		p = filepath.Join(base, p)
	}
	return canonicalWithExistingPrefix(filepath.Clean(p))
}

func initTargetPath(global, rest []string) string {
	dir := ""
	skip := false
	end := false
	for _, a := range rest {
		if skip {
			skip = false
			continue
		}
		if !end {
			switch a {
			case "--":
				end = true
				continue
			case "-b", "--initial-branch", "--template", "--separate-git-dir", "--object-format", "--ref-format":
				skip = true
				continue
			}
			if strings.HasPrefix(a, "-") {
				continue
			}
		}
		dir = a
	}
	base, gitDir := effectiveCwdAndGitDir(global)
	if dir == "" && gitDir != "" {
		dir = gitDir
	}
	return resolveTargetPath(base, dir)
}

func cloneTargetPath(global, rest []string) string {
	pos := 0
	dir := ""
	skip := false
	end := false
	for _, a := range rest {
		if skip {
			skip = false
			continue
		}
		if !end {
			switch a {
			case "--":
				end = true
				continue
			case "-j", "--jobs", "--template", "--reference", "--reference-if-able",
				"-o", "--origin", "-b", "--branch", "--revision", "-u", "--upload-pack",
				"--depth", "--shallow-since", "--shallow-exclude", "--separate-git-dir",
				"--ref-format", "-c", "--config", "--server-option", "--filter", "--bundle-uri":
				skip = true
				continue
			}
			if strings.HasPrefix(a, "-") {
				continue
			}
		}
		pos++
		if pos == 2 {
			dir = a
			break
		}
	}
	base, _ := effectiveCwdAndGitDir(global)
	return resolveTargetPath(base, dir)
}

func (c shimGitConfig) initOutsideLive(global, rest []string) bool {
	return !c.pathLive(initTargetPath(global, rest))
}

func (c shimGitConfig) hooksScope(args []string) bool {
	hit := false
	for _, a := range args {
		low := strings.ToLower(a)
		if strings.Contains(low, "hookspath") || low == "--no-verify" || low == "-n" {
			hit = true
			break
		}
	}
	if !hit {
		return false
	}
	scan := scanGitArgs(args)
	// A read-only ls-remote runs no hooks and moves no refs, so it bypasses nothing.
	if scan.sub == "ls-remote" {
		return false
	}
	if c.repoCommonDir == "" {
		return !c.unscopedFixture(scan)
	}
	switch scan.sub {
	case "init":
		return c.pathLive(initTargetPath(scan.global, scan.rest))
	case "clone":
		return c.pathLive(cloneTargetPath(scan.global, scan.rest))
	}
	if c.isInvocationLive(scan, "") {
		return true
	}
	if scan.sub == "push" || scan.sub == "receive-pack" {
		realGit, ok := shimResolveGit(c.shimBin)
		if ok && c.destLive(scan.sub, scan.rest, realGit, scan) {
			return true
		}
	}
	return false
}

// unscopedFixture reports whether, with no live repository known, the invocation runs in a fixture
// repository under $TMPDIR: its effective cwd (after -C) and any git directory it names must sit
// there and outside the lane's own paths.
func (c shimGitConfig) unscopedFixture(scan gitScanResult) bool {
	tmp := os.Getenv("TMPDIR")
	if tmp == "" {
		return false
	}
	tmp = canonicalPath(tmp)
	cwd, gitDir := effectiveCwdAndGitDir(scan.global)
	if c.pathLive(cwd) {
		return false
	}
	if gitDir != "" && !shimWithinPath(canonicalPath(gitDir), tmp) {
		return false
	}
	return shimWithinPath(cwd, tmp)
}

func (c shimGitConfig) checkHooks(args []string) (int, bool) {
	expectC := 0
	sub := ""
	invoked := scanGitArgs(args).sub
	hooklessPlumbing := invoked == "init" || invoked == "clone"
	allowHooklessPlumbing := func(config string) bool {
		return hooklessPlumbing && strings.EqualFold(config, "core.hooksPath=/dev/null")
	}
	end := false
	cfgRO := false
	for _, a := range args {
		if expectC == 1 {
			expectC = 0
			low := strings.ToLower(a)
			if allowHooklessPlumbing(low) {
				continue
			}
			if low == "core.hookspath" || strings.HasPrefix(low, "core.hookspath=") {
				return c.refuse("hooks-bypass", "core.hooksPath cannot be overridden in lane runs",
					"use the repository's configured hooks without core.hooksPath.", "core.hooksPath", args), true
			}
			continue
		}
		if end {
			continue
		}
		switch a {
		case "--":
			end = true
			continue
		case "-c":
			if sub == "" {
				expectC = 1
				continue
			}
		case "-C", "--git-dir", "--work-tree", "--namespace", "--super-prefix", "--config-env":
			if sub == "" {
				expectC = 2
				continue
			}
		case "--no-verify":
			return c.refuse("no-verify", "--no-verify is forbidden in lane runs",
				"fix the hook failure instead of skipping verification with --no-verify.", "--no-verify", args), true
		default:
			if sub == "" && strings.HasPrefix(a, "-c") {
				low := strings.ToLower(a[2:])
				if allowHooklessPlumbing(low) {
					continue
				}
				if low == "core.hookspath" || strings.HasPrefix(low, "core.hookspath=") {
					return c.refuse("hooks-bypass", "core.hooksPath cannot be overridden in lane runs",
						"use the repository's configured hooks without core.hooksPath.", "core.hooksPath", args), true
				}
				continue
			}
		}
		if expectC == 2 {
			expectC = 0
			continue
		}
		if sub == "" {
			if !strings.HasPrefix(a, "-") {
				sub = a
			}
			continue
		}
		switch sub {
		case "commit":
			if a == "-n" {
				return c.refuse("no-verify", "git commit -n (--no-verify) is forbidden in lane runs",
					"fix the hook failure instead of skipping verification.", "--no-verify", args), true
			}
		case "config":
			switch a {
			case "--get", "--get-all", "--get-regexp", "--get-urlmatch", "--list", "-l", "--show-origin", "--show-scope":
				cfgRO = true
			default:
				low := strings.ToLower(a)
				if !cfgRO && (low == "core.hookspath" || strings.HasPrefix(low, "core.hookspath=")) {
					return c.refuse("hooks-bypass", "git config core.hooksPath is forbidden in lane runs",
						"use the repository's configured hooks without core.hooksPath.", "core.hooksPath", args), true
				}
			}
		}
	}
	return 0, false
}

func (c shimGitConfig) checkMechanic(args []string) (int, bool) {
	if c.seat != "mechanic" {
		return 0, false
	}
	scan := scanGitArgs(args)
	switch scan.sub {
	case "push":
		return c.refuse("mechanic-publish", "git push is forbidden on the mechanic seat",
			"commit to the lane branch; only the drain push controller publishes refs/tillr/green.", "push", args), true
	case "remote":
		sub := ""
		for _, a := range scan.rest {
			if a == "-h" || a == "--help" || a == "-v" || a == "--verbose" || strings.HasPrefix(a, "-") {
				continue
			}
			sub = a
			break
		}
		switch sub {
		case "", "show", "get-url":
		default:
			return c.refuse("mechanic-publish", "git remote "+sub+" is forbidden on the mechanic seat",
				"do not mutate git remotes from the mechanic seat.", "remote "+sub, args), true
		}
	case "update-ref", "symbolic-ref":
		return c.refuse("mechanic-history", "git "+scan.sub+" is forbidden on the mechanic seat",
			"do not rewrite git refs directly from the mechanic seat.", scan.sub, args), true
	}
	return 0, false
}

func (c shimGitConfig) stepLabel() string {
	if c.nodeID != "" {
		return "step " + c.nodeID
	}
	if c.seat != "" {
		return "read-only step (seat " + c.seat + ")"
	}
	return "read-only step"
}

func (c shimGitConfig) roDeny(sub, hit string) (string, string, string, string, bool) {
	if hit == "" {
		hit = sub
	}
	return "read-only",
		fmt.Sprintf("%s has read_only access (git %s is forbidden in the lane worktree)", c.stepLabel(), sub),
		"write outputs only under $TILLR_OUTPUTS_DIR or $TILLR_SCRATCH_DIR and answer without editing or committing in the lane worktree",
		hit, true
}

func (c shimGitConfig) cloneAllowedReadOnly(scan gitScanResult) bool {
	target := cloneTargetPath(scan.global, scan.rest)
	if target == "" || c.pathLive(target) {
		return false
	}
	if c.scratchDir != "" && shimWithinPath(target, canonicalWithExistingPrefix(c.scratchDir)) {
		return true
	}
	if tmp := os.Getenv("TMPDIR"); tmp != "" && shimWithinPath(target, canonicalWithExistingPrefix(tmp)) {
		return true
	}
	return false
}

func (c shimGitConfig) judgeReadOnly(scan gitScanResult) (string, string, string, string, bool) {
	sub, rest := scan.sub, scan.rest
	if isAlwaysAllowedReadOnlyGitSub(sub) {
		return "", "", "", "", false
	}
	switch sub {
	case "clone":
		for _, a := range rest {
			if a == "-h" || a == "--help" {
				return "", "", "", "", false
			}
		}
		if c.cloneAllowedReadOnly(scan) {
			return "", "", "", "", false
		}
		return c.roDeny(sub, "clone")
	case "hash-object":
		for _, a := range rest {
			if a == "--" {
				break
			}
			if a == "-w" || strings.HasPrefix(a, "-w") || (strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.ContainsRune(a[1:], 'w')) {
				return c.roDeny(sub, "hash-object -w")
			}
		}
		return "", "", "", "", false
	case "archive":
		for _, a := range rest {
			if a == "--" {
				break
			}
			if a == "-o" || strings.HasPrefix(a, "-o") || a == "--output" || strings.HasPrefix(a, "--output=") {
				return c.roDeny(sub, "archive -o")
			}
		}
		return "", "", "", "", false
	case "config":
		ro := false
		for _, a := range rest {
			switch a {
			case "-h", "--help":
				return "", "", "", "", false
			case "--add", "--replace-all", "--unset", "--unset-all", "--rename-section", "--remove-section", "--edit", "-e":
				return c.roDeny(sub, "config")
			case "-l", "--list", "--get", "--get-all", "--get-regexp":
				ro = true
			}
		}
		if ro {
			return "", "", "", "", false
		}
		return c.roDeny(sub, "config")
	case "branch":
		ro := false
		pos := 0
		for _, a := range rest {
			switch a {
			case "-h", "--help":
				return "", "", "", "", false
			case "-d", "-D", "-m", "-M", "-c", "-C", "--delete", "--move", "--copy",
				"--set-upstream-to", "--unset-upstream", "--edit-description", "-f", "--force", "-u":
				return c.roDeny(sub, "branch")
			case "-l", "--list", "--show-current", "--contains", "--no-contains", "--merged", "--no-merged", "-a", "--all", "-r", "--remotes":
				ro = true
			default:
				if strings.HasPrefix(a, "--set-upstream-to=") {
					return c.roDeny(sub, "branch")
				}
				if !strings.HasPrefix(a, "-") {
					pos++
				}
			}
		}
		if pos > 0 && !ro {
			return c.roDeny(sub, "branch")
		}
		return "", "", "", "", false
	case "tag":
		for _, a := range rest {
			if a == "-h" || a == "--help" || a == "-l" || a == "--list" || a == "-v" || a == "--verify" || strings.HasPrefix(a, "-n") {
				continue
			}
			return c.roDeny(sub, "tag")
		}
		return "", "", "", "", false
	case "worktree":
		wtSub := ""
		for _, a := range rest {
			if a == "-h" || a == "--help" {
				return "", "", "", "", false
			}
			if !strings.HasPrefix(a, "-") {
				wtSub = a
				break
			}
		}
		if wtSub == "list" {
			return "", "", "", "", false
		}
		return c.roDeny(sub, "worktree")
	case "remote":
		rmSub := ""
		for _, a := range rest {
			if a == "-h" || a == "--help" || a == "-v" || a == "--verbose" || strings.HasPrefix(a, "-") {
				continue
			}
			rmSub = a
			break
		}
		if rmSub == "" || rmSub == "show" || rmSub == "get-url" {
			return "", "", "", "", false
		}
		return c.roDeny(sub, "remote")
	case "bundle":
		bndSub := ""
		for _, a := range rest {
			if a == "-h" || a == "--help" {
				return "", "", "", "", false
			}
			if !strings.HasPrefix(a, "-") {
				bndSub = a
				break
			}
		}
		if bndSub == "list-heads" || bndSub == "verify" {
			return "", "", "", "", false
		}
		return c.roDeny(sub, "bundle")
	default:
		return c.roDeny(sub, sub)
	}
}

func (c shimGitConfig) branchProtected(name string) bool {
	if name == "main" || strings.HasPrefix(name, "patch/") {
		return true
	}
	if strings.HasPrefix(name, "tillr/") {
		if c.laneBranch == "" {
			return false
		}
		return name != c.laneBranch
	}
	return false
}

func (c shimGitConfig) refProtected(ref string, scan gitScanResult, realGit string) bool {
	switch {
	case strings.HasPrefix(ref, "refs/tillr/"):
		return true
	case strings.HasPrefix(ref, "refs/heads/"):
		return c.branchProtected(strings.TrimPrefix(ref, "refs/heads/"))
	case strings.HasPrefix(ref, "heads/"):
		return c.branchProtected(strings.TrimPrefix(ref, "heads/"))
	case strings.HasPrefix(ref, "refs/"):
		return false
	case ref == "HEAD":
		cur, ok := c.runRealGit(realGit, scan.global, "symbolic-ref", "-q", "HEAD")
		if !ok {
			return false
		}
		return c.branchProtected(strings.TrimPrefix(cur, "refs/heads/"))
	default:
		return c.branchProtected(ref)
	}
}

func (c shimGitConfig) currentProtected(scan gitScanResult, realGit string) bool {
	cur, ok := c.runRealGit(realGit, scan.global, "symbolic-ref", "-q", "HEAD")
	if !ok {
		return false
	}
	return c.branchProtected(strings.TrimPrefix(cur, "refs/heads/"))
}

func (c shimGitConfig) judgeLanding(scan gitScanResult, realGit string) (string, string, string, string, bool) {
	rest := scan.rest
	switch scan.sub {
	case "update-ref":
		i := 0
		for i < len(rest) {
			a := rest[i]
			switch a {
			case "-m":
				i += 2
			case "--stdin":
				return "update-ref",
					"update-ref --stdin cannot be checked against the live repository's protected refs",
					"name each ref on the command line, on your own branch only",
					"--stdin", true
			default:
				if strings.HasPrefix(a, "-") {
					i++
					continue
				}
				if c.refProtected(a, scan, realGit) {
					return "update-ref",
						a + " is a protected ref of the live repository (refs/tillr/*, main, patch/*, trunk HEAD, or another lane's branch)",
						"move only refs/heads/" + orPlaceholder(c.laneBranch, "<your lane branch>") + "; refs in a git init fixture under $TMPDIR are unrestricted",
						a, true
				}
				return "", "", "", "", false
			}
		}
	case "branch":
		mut := 0
		list := false
		var names []string
		for i := 0; i < len(rest); i++ {
			a := rest[i]
			switch a {
			case "-d", "-D", "--delete":
				mut = 3
			case "-m", "-M", "--move", "-c", "-C", "--copy":
				if mut != 3 {
					mut = 2
				}
			case "-f", "--force", "--edit-description", "--unset-upstream":
				if mut == 0 {
					mut = 1
				}
			case "-u", "--set-upstream-to":
				if mut == 0 {
					mut = 1
				}
				if i+1 < len(rest) {
					i++
				}
			case "-l", "--list", "-a", "-r", "--show-current", "-v", "-vv", "--verbose":
				list = true
			case "--contains", "--no-contains", "--merged", "--no-merged", "--points-at":
				list = true
				if i+1 < len(rest) {
					i++
				}
			default:
				if strings.HasPrefix(a, "--set-upstream-to=") {
					if mut == 0 {
						mut = 1
					}
				} else if !strings.HasPrefix(a, "-") {
					names = append(names, a)
				}
			}
		}
		if list && mut == 0 {
			return "", "", "", "", false
		}
		if len(names) == 0 {
			if mut == 0 {
				return "", "", "", "", false
			}
			curb, ok := c.runRealGit(realGit, scan.global, "symbolic-ref", "-q", "--short", "HEAD")
			if !ok {
				return "", "", "", "", false
			}
			names = []string{curb}
		}
		var check []string
		switch mut {
		case 0, 1:
			check = names[:1]
		case 3:
			check = names
		case 2:
			if len(names) == 1 {
				if curb, ok := c.runRealGit(realGit, scan.global, "symbolic-ref", "-q", "--short", "HEAD"); ok {
					check = []string{curb, names[0]}
				}
			} else {
				check = names[:2]
			}
		}
		for _, n := range check {
			if c.branchProtected(n) {
				return "branch",
					"branch " + n + " is main, a patch/* delivery branch, or another lane's branch",
					"change only your own lane branch " + c.laneBranch + "; the loop moves the trunk and delivery branches",
					n, true
			}
		}
	case "checkout", "switch":
		flag := "-B"
		if scan.sub == "switch" {
			flag = "-C"
		}
		for i := 0; i < len(rest); i++ {
			if rest[i] == flag || rest[i] == "--force-create" {
				if i+1 < len(rest) && c.branchProtected(rest[i+1]) {
					return "branch",
						flag + " " + rest[i+1] + " resets main, a patch/* delivery branch, or another lane's branch",
						"change only your own lane branch " + c.laneBranch,
						rest[i+1], true
				}
			}
		}
	case "reset":
		if !c.currentProtected(scan, realGit) {
			return "", "", "", "", false
		}
		flag := false
		end := false
		for _, a := range rest {
			if end {
				continue
			}
			switch a {
			case "--":
				end = true
			case "--soft", "--mixed", "--hard", "--merge", "--keep":
				flag = true
			default:
				if !strings.HasPrefix(a, "-") {
					if _, ok := c.runRealGit(realGit, scan.global, "rev-parse", "--verify", "-q", a+"^{commit}"); ok {
						flag = true
					}
				}
			}
		}
		if flag {
			return "reset",
				"reset would move the checked-out main, patch/* or another lane's branch of the live repository",
				"reset only your own lane branch " + c.laneBranch,
				"reset", true
		}
	case "worktree":
		act := ""
		var paths []string
		for _, a := range rest {
			if strings.HasPrefix(a, "-") {
				continue
			}
			if act == "" {
				act = a
			} else {
				paths = append(paths, a)
			}
		}
		switch act {
		case "list", "":
			return "", "", "", "", false
		case "prune":
			return "worktree",
				"worktree prune drops records of every worktree of the live repository",
				"remove only worktrees you made under $TILLR_SCRATCH_DIR, with git worktree remove <path>",
				"prune", true
		case "add", "remove", "move", "unlock", "lock", "repair":
		default:
			return "", "", "", "", false
		}
		if len(paths) == 0 {
			return "worktree",
				"worktree " + act + " without a path addresses every worktree of the live repository",
				"name a worktree under $TILLR_SCRATCH_DIR",
				act, true
		}
		for i, p := range paths {
			if act == "add" && i > 0 {
				break
			}
			phys := canonicalWithExistingPrefix(absJoin(p))
			if !shimWithinPath(phys, c.scratchDir) {
				return "worktree",
					"worktree " + act + " of " + phys + " is outside this run's scratch directory",
					"make and remove worktrees only under $TILLR_SCRATCH_DIR (" + orPlaceholder(c.scratchDir, "the run scratch") + ")",
					phys, true
			}
		}
	case "rebase":
		return c.judgeRebase(scan, realGit)
	case "pull":
		return "pull",
			"git pull moves the live repository's checked-out branch from another ref",
			"fetch is not needed in a lane: your branch already holds the trunk you were staged on; rebase onto what the loop gives you",
			"pull", true
	case "receive-pack":
		return "receive-pack",
			"receive-pack writes refs into the live repository",
			"only the loop lands commits onto the trunk",
			"receive-pack", true
	case "gc", "repack", "prune", "pack-refs":
		return "maintenance",
			"git " + scan.sub + " rewrites the live repository's object and ref storage under every lane",
			"leave maintenance to the owner; run it in a git init fixture if you are testing it",
			scan.sub, true
	case "fetch":
		for _, a := range rest {
			if a == "--update-head-ok" {
				return "fetch-update-head",
					"fetch --update-head-ok overwrites the checked-out branch's head in the live repository",
					"fetch without --update-head-ok into refs outside the checked-out branches",
					"--update-head-ok", true
			}
		}
	case "push":
		return "push",
			"git push from or to the live repository moves shared refs",
			"only the loop delivers commits; commit on your lane branch and call land",
			"push", true
	}
	return "", "", "", "", false
}

func (c shimGitConfig) judgeRebase(scan gitScanResult, realGit string) (string, string, string, string, bool) {
	for _, a := range scan.rest {
		switch a {
		case "--abort", "--continue", "--skip", "--quit", "--edit-todo", "--show-current-patch":
			return "", "", "", "", false
		}
	}
	if c.currentProtected(scan, realGit) {
		return "rebase",
			"rebase would rewrite the checked-out main, patch/* or another lane's branch of the live repository",
			"rebase only your own lane branch " + c.laneBranch,
			"rebase", true
	}
	onto := ""
	up := ""
	var br []string
	n := 0
	root := false
	want := ""
	for _, a := range scan.rest {
		if want != "" {
			if want == "onto" {
				onto = a
			}
			want = ""
			continue
		}
		switch a {
		case "--root":
			root = true
		case "--onto":
			want = "onto"
		case "-x", "--exec", "-s", "--strategy", "-X", "--strategy-option":
			want = "skip"
		default:
			if strings.HasPrefix(a, "--onto=") {
				onto = strings.TrimPrefix(a, "--onto=")
			} else if !strings.HasPrefix(a, "-") {
				n++
				if n == 1 {
					up = a
				} else {
					br = append(br, a)
				}
			}
		}
	}
	remedy := "rebasing onto main leaves the recorded base stale; commit on your lane branch and call land (the loop merges onto main), or use rebase_trunk / tillr-run lane-rebase when your harness offers it; a git init fixture under $TMPDIR is unrestricted"
	if root {
		return "rebase", "git rebase --root rewrites history below the lane's base", remedy, "--root", true
	}
	floor := c.rebaseFloor()
	if floor == "" {
		return "rebase", "the lane's base commit is unknown, so a rebase target cannot be checked against <base>..HEAD", remedy, "rebase", true
	}
	if len(br) > 0 {
		brStr := strings.Join(br, " ")
		cur, _ := c.runRealGit(realGit, scan.global, "symbolic-ref", "-q", "--short", "HEAD")
		if brStr != "HEAD" && brStr != cur {
			return "rebase",
				"git rebase names another branch (" + brStr + ") to check out and rewrite",
				"rebase only your own lane branch " + c.laneBranch,
				brStr, true
		}
	}
	if up == "" && onto == "" {
		var ok bool
		up, ok = c.runRealGit(realGit, scan.global, "rev-parse", "--abbrev-ref", "-q", "@{upstream}")
		if !ok || up == "" {
			return "", "", "", "", false
		}
	}
	for _, t := range []string{up, onto} {
		if t == "" {
			continue
		}
		if !c.rebaseOperandOK(t, floor, scan, realGit) {
			return "rebase",
				t + " is not a commit inside the lane's <base>..HEAD range (base " + floor + ")",
				remedy, t, true
		}
	}
	return "", "", "", "", false
}

func (c shimGitConfig) rebaseFloor() string {
	if c.scratchDir != "" {
		if raw, err := os.ReadFile(filepath.Join(c.scratchDir, "rebased-base.json")); err == nil {
			var doc struct {
				EffectiveBaseSHA string `json:"effective_base_sha"`
			}
			if json.Unmarshal(raw, &doc) == nil && doc.EffectiveBaseSHA != "" {
				return doc.EffectiveBaseSHA
			}
		}
	}
	return c.goalBase
}

func (c shimGitConfig) rebaseOperandOK(rev, floor string, scan gitScanResult, realGit string) bool {
	if rev == "HEAD" {
		return true
	}
	if strings.HasPrefix(rev, "refs/tillr/") || rev == "main" || strings.HasPrefix(rev, "patch/") ||
		rev == "refs/heads/main" || strings.HasPrefix(rev, "refs/heads/patch/") ||
		strings.HasSuffix(rev, "/main") || strings.Contains(rev, "/patch/") {
		return false
	}
	if c.refProtected(rev, scan, realGit) {
		return false
	}
	sha, ok := c.runRealGit(realGit, scan.global, "rev-parse", "--verify", "-q", rev+"^{commit}")
	if !ok || sha == "" {
		return false
	}
	if _, ok := c.runRealGit(realGit, scan.global, "merge-base", "--is-ancestor", floor, sha); !ok {
		return false
	}
	if _, ok := c.runRealGit(realGit, scan.global, "merge-base", "--is-ancestor", sha, "HEAD"); !ok {
		return false
	}
	return true
}

func absJoin(p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	cwd, err := os.Getwd()
	if err != nil {
		return p
	}
	return filepath.Join(cwd, p)
}

func orPlaceholder(s, fallback string) string {
	if s != "" {
		return s
	}
	return fallback
}

func (c shimGitConfig) guard(rule, why, remedy, target string, args []string, realGit string) int {
	if handled, code := c.tryBypass(rule, target, args); handled {
		if code == 0 {
			return c.forwardWith(realGit, args)
		}
		return code
	}
	return c.refuse(rule, why, remedy, target, args)
}

func (c shimGitConfig) refuse(rule, why, remedy, target string, args []string) int {
	fmt.Fprintf(os.Stderr, "tillr-shim (git/%s): refused in lane worker (%s, %s): %s\n",
		rule, orPlaceholder(c.laneID, "?"), orPlaceholder(c.runID, "?"), why)
	fmt.Fprintf(os.Stderr, "  Remedy: %s\n", remedy)
	_ = c.recordEvent("shim.refusal", rule, "", target, args)
	return 1
}

func (c shimGitConfig) tryBypass(rule, target string, args []string) (bool, int) {
	varName := "TILLR_SHIM_BYPASS_GIT_" + strings.ToUpper(strings.ReplaceAll(rule, "-", "_"))
	reason, ok := os.LookupEnv(varName)
	if !ok {
		return false, 0
	}
	flat := strings.ToLower(strings.Join(strings.Fields(reason), ""))
	switch flat {
	case "", "1", "true", "yes", "0", "false", "no", "y", "n", "on", "off":
		fmt.Fprintf(os.Stderr, "tillr-shim (git/%s): bypass rejected: %s needs a prose reason, not an empty or boolean value\n", rule, varName)
		fmt.Fprintf(os.Stderr, "  Remedy: set %s to one sentence saying why this shim must be bypassed.\n", varName)
		return true, 1
	}
	if !c.hasPriorRefusal("git", rule) {
		return false, 0
	}
	if err := c.recordEvent("shim.bypass", rule, reason, target, args); err != nil {
		fmt.Fprintf(os.Stderr, "tillr-shim (git/%s): bypass refused: the audit record could not be written to %s\n", rule, c.shimLog)
		fmt.Fprintf(os.Stderr, "  Remedy: restore write access to the run trace directory, or drop %s.\n", varName)
		return true, 1
	}
	return true, 0
}

func (c shimGitConfig) hasPriorRefusal(tool, rule string) bool {
	if c.shimLog == "" {
		return false
	}
	f, err := os.Open(c.shimLog)
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var rec struct {
			Kind  string `json:"kind"`
			RunID string `json:"run_id"`
			Tool  string `json:"tool"`
			Rule  string `json:"rule"`
		}
		if json.Unmarshal(sc.Bytes(), &rec) == nil &&
			rec.Kind == "shim.refusal" && rec.RunID == c.runID && rec.Tool == tool && rec.Rule == rule {
			return true
		}
	}
	return false
}

func (c shimGitConfig) recordEvent(kind, rule, reason, target string, args []string) error {
	if c.shimLog == "" {
		return fmt.Errorf("TILLR_SHIM_LOG is empty")
	}
	cwd, _ := os.Getwd()
	argv := make([]string, 0, 1+len(args))
	argv = append(argv, "git")
	argv = append(argv, args...)
	tsStr := fmt.Sprintf("%.3f", float64(time.Now().UnixNano())/1e9)
	rec := struct {
		V      int             `json:"v"`
		Kind   string          `json:"kind"`
		TS     json.RawMessage `json:"ts"`
		RunID  string          `json:"run_id"`
		LaneID string          `json:"lane_id"`
		ItemID string          `json:"item_id"`
		Tool   string          `json:"tool"`
		Rule   string          `json:"rule"`
		Reason string          `json:"reason,omitempty"`
		Cwd    string          `json:"cwd"`
		Argv   []string        `json:"argv"`
		Target string          `json:"target"`
	}{
		V:      1,
		Kind:   kind,
		TS:     json.RawMessage(tsStr),
		RunID:  c.runID,
		LaneID: c.laneID,
		ItemID: c.itemID,
		Tool:   "git",
		Rule:   rule,
		Reason: reason,
		Cwd:    cwd,
		Argv:   argv,
		Target: target,
	}
	if kind != "shim.bypass" {
		rec.Reason = ""
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(rec); err != nil {
		return err
	}
	f, err := os.OpenFile(c.shimLog, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(buf.Bytes())
	return err
}
