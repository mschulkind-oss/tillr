// Package landlock builds and applies Linux Landlock filesystem and TCP port
// policies for `go test -exec` invocations in tillr-gate.
package landlock

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

const (
	// ExecFace is the tillr-gate subcommand used as a `go test -exec` wrapper.
	ExecFace = "landlock-exec"
	// PolicyEnv is the environment variable pointing to the serialized Policy JSON.
	PolicyEnv = "TILLR_LANDLOCK_POLICY"
)

// Policy defines the filesystem and TCP port allowlist enforced by landlock-exec.
type Policy struct {
	ReadWrite        []string          `json:"read_write"`
	ReadOnly         []string          `json:"read_only"`
	ReadDirOnly      []string          `json:"read_dir_only,omitempty"`
	ChildEnv         map[string]string `json:"child_env,omitempty"`
	AllowLoopbackTCP bool              `json:"allow_loopback_tcp"`
	EphemeralPortMin uint16            `json:"ephemeral_port_min,omitempty"`
	EphemeralPortMax uint16            `json:"ephemeral_port_max,omitempty"`
}

// PolicyOptions describes the inputs needed to construct a Policy for one test invocation.
type PolicyOptions struct {
	RepoRoot         string
	PackageDirs      []string
	ModuleRoots      []string
	ReadPaths        []string
	BuildDirs        []string
	BuildFiles       []string
	ScratchDir       string
	NotifyDir        string
	BinCacheDir      string
	GoCacheDir       string
	GoRoot           string
	GoModCache       string
	UVCacheDir       string
	PathEnv          string
	ExePath          string
	AllowLoopbackTCP bool
}

// BuildPolicy constructs a deduplicated Policy from the given PolicyOptions.
func BuildPolicy(opts PolicyOptions) Policy {
	var rw []string
	rwSeen := make(map[string]bool)
	addRW := func(p string) {
		p = cleanAbs(p)
		if p == "" || rwSeen[p] {
			return
		}
		rwSeen[p] = true
		rw = append(rw, p)
	}

	var ro []string
	roSeen := make(map[string]bool)
	var rd []string
	rdSeen := make(map[string]bool)
	addRO := func(p string) {
		p = cleanAbs(p)
		if p == "" || rwSeen[p] || roSeen[p] {
			return
		}
		roSeen[p] = true
		ro = append(ro, p)
	}
	repoAbs := cleanAbs(opts.RepoRoot)
	addAncestorReadDirs := func(p string) {
		if repoAbs == "" || p == "" || !isSubpath(p, repoAbs) {
			return
		}
		cur := filepath.Dir(p)
		for cur != "" && isSubpath(cur, repoAbs) {
			if !rwSeen[cur] && !roSeen[cur] && !rdSeen[cur] {
				rdSeen[cur] = true
				rd = append(rd, cur)
			}
			if cur == repoAbs {
				break
			}
			next := filepath.Dir(cur)
			if next == cur {
				break
			}
			cur = next
		}
	}

	addRW(opts.ScratchDir)
	// A Unix socket path holds at most 108 bytes, so tests that bind a socket use
	// short directories under /tmp (and notify's /tmp/tillr-<uid> fallback) rather
	// than the long invocation scratch. /tmp is granted only when it holds no
	// repository input: never when the repository itself lives under /tmp.
	if repoAbs := cleanAbs(opts.RepoRoot); repoAbs == "" || !isSubpath(repoAbs, "/tmp") {
		addRW("/tmp")
	}
	if opts.NotifyDir != "" {
		if notifyAbs := cleanAbs(opts.NotifyDir); notifyAbs != "" && (repoAbs == "" || (!isSubpath(notifyAbs, repoAbs) && !isSubpath(repoAbs, notifyAbs))) {
			addRW(notifyAbs)
		}
	}
	if opts.BinCacheDir != "" {
		addRW(opts.BinCacheDir)
	}
	if opts.UVCacheDir != "" {
		uvAbs := cleanAbs(opts.UVCacheDir)
		tillrDir := ""
		if repoAbs != "" {
			tillrDir = filepath.Join(repoAbs, ".tillr")
		}
		if uvAbs != "" && (repoAbs == "" || !isSubpath(uvAbs, repoAbs) || isSubpath(uvAbs, tillrDir)) {
			if info, err := os.Stat(uvAbs); err == nil && info.IsDir() {
				addRW(uvAbs)
			}
		}
	}

	for _, sys := range []string{
		"/nix/store",
		"/usr",
		"/bin",
		"/sbin",
		"/lib",
		"/lib64",
		"/etc",
		"/proc",
		"/run/current-system",
		"/run/yolo/packages",
		"/mise",
	} {
		addRO(sys)
	}

	addRO(opts.GoRoot)
	addRO(opts.GoModCache)
	if opts.GoCacheDir != "" && opts.GoCacheDir != "off" {
		addRO(opts.GoCacheDir)
	}

	for _, entry := range filepath.SplitList(opts.PathEnv) {
		if entry == "" {
			continue
		}
		abs := cleanAbs(entry)
		if abs == "" {
			continue
		}
		if repoAbs != "" && isSubpath(abs, repoAbs) {
			continue
		}
		addRO(abs)
		if real, err := filepath.EvalSymlinks(abs); err == nil {
			realAbs := cleanAbs(real)
			if repoAbs == "" || !isSubpath(realAbs, repoAbs) {
				addRO(realAbs)
			}
		}
		if shimDir := laneShimDir(abs); shimDir != "" && (repoAbs == "" || !isSubpath(shimDir, repoAbs)) {
			addRO(shimDir)
		}
	}

	if opts.ExePath != "" {
		addRO(cleanAbs(opts.ExePath))
	}

	for _, cfg := range ToolchainConfigPaths(repoAbs) {
		addRO(cfg)
	}
	// git reads the user's global configuration (~/.gitconfig and
	// ~/.config/git/) whenever a test clears GIT_CONFIG_GLOBAL or XDG_CONFIG_HOME
	// from its child's environment, and refuses to run when it exists but is
	// unreadable.
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		for _, gc := range []string{
			filepath.Join(home, ".gitconfig"),
			filepath.Join(home, ".config", "git"),
		} {
			if _, serr := os.Stat(gc); serr == nil && (repoAbs == "" || !isSubpath(gc, repoAbs)) {
				addRO(gc)
			}
		}
	}

	if repoAbs != "" {
		addGitMetadataRO(repoAbs, addRO)
	}
	for _, dir := range opts.PackageDirs {
		p := resolveRepoPath(repoAbs, dir)
		addRO(p)
		addAncestorReadDirs(p)
	}
	// Module-graph metadata (go.mod and go.sum only, never sources): `go` reads
	// the go.mod of the module it starts in and of every module a local replace
	// directive names, transitively, even when none of their packages are built.
	// The roots are the declared modules plus every module under tools/; the rest
	// is computed from their go.mod files, never hand-listed.
	var modRoots []string
	for _, mod := range opts.ModuleRoots {
		if modAbs := resolveRepoPath(repoAbs, mod); modAbs != "" {
			modRoots = append(modRoots, modAbs)
		}
	}
	if repoAbs != "" {
		matches, _ := filepath.Glob(filepath.Join(repoAbs, "tools", "*", "go.mod"))
		for _, m := range matches {
			modRoots = append(modRoots, filepath.Dir(m))
		}
	}
	for _, modAbs := range ReplaceGraph(modRoots) {
		addRO(filepath.Join(modAbs, "go.mod"))
		addRO(filepath.Join(modAbs, "go.sum"))
		addAncestorReadDirs(modAbs)
	}
	for _, rp := range opts.ReadPaths {
		p := resolveRepoPath(repoAbs, rp)
		addRO(p)
		addAncestorReadDirs(p)
	}
	for _, bd := range opts.BuildDirs {
		p := resolveRepoPath(repoAbs, bd)
		addRO(p)
		addAncestorReadDirs(p)
	}
	for _, bf := range opts.BuildFiles {
		p := resolveRepoPath(repoAbs, bf)
		addRO(p)
		addAncestorReadDirs(p)
	}

	var filteredRD []string
	for _, dir := range rd {
		if !rwSeen[dir] && !roSeen[dir] {
			filteredRD = append(filteredRD, dir)
		}
	}

	var childEnv map[string]string
	if scratchAbs := cleanAbs(opts.ScratchDir); scratchAbs != "" {
		childEnv = make(map[string]string, 2)
		if strings.TrimSpace(opts.GoCacheDir) == "off" {
			childEnv["GOCACHEPROG"] = ""
		} else {
			privateGoCache := filepath.Join(scratchAbs, "go-cache")
			childEnv["GOCACHE"] = privateGoCache
			goCacheAbs := cleanAbs(opts.GoCacheDir)
			exeAbs := cleanAbs(opts.ExePath)
			if goCacheAbs != "" && exeAbs != "" {
				childEnv["GOCACHEPROG"] = QuotedGoCacheOverlayCommand(exeAbs, goCacheAbs, privateGoCache)
			} else {
				childEnv["GOCACHEPROG"] = ""
			}
		}
	}

	if ignored := deniedRepoToolchainConfigs(repoAbs, roSeen, rwSeen); len(ignored) > 0 {
		if childEnv == nil {
			childEnv = make(map[string]string, 1)
		}
		childEnv["MISE_IGNORED_CONFIG_PATHS"] = mergePathList(os.Getenv("MISE_IGNORED_CONFIG_PATHS"), ignored)
	}

	return Policy{
		ReadWrite:        rw,
		ReadOnly:         ro,
		ReadDirOnly:      filteredRD,
		ChildEnv:         childEnv,
		AllowLoopbackTCP: opts.AllowLoopbackTCP,
	}
}

func addGitMetadataRO(repoAbs string, addRO func(string)) {
	gitPath := filepath.Join(repoAbs, ".git")
	info, err := os.Stat(gitPath)
	if err != nil {
		return
	}
	addRO(gitPath)
	if info.IsDir() {
		return
	}
	raw, err := os.ReadFile(gitPath)
	if err != nil {
		return
	}
	line := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(line, "gitdir:") {
		return
	}
	gitDir := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
	if gitDir == "" {
		return
	}
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(repoAbs, gitDir)
	}
	gitDir = cleanAbs(gitDir)
	addRO(gitDir)
	if commondirRaw, err := os.ReadFile(filepath.Join(gitDir, "commondir")); err == nil {
		cd := strings.TrimSpace(string(commondirRaw))
		if cd != "" {
			if !filepath.IsAbs(cd) {
				cd = filepath.Join(gitDir, cd)
			}
			addRO(cleanAbs(cd))
		}
	}
}

// WritePolicy writes p as JSON to path.
func WritePolicy(path string, p Policy) error {
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

// ReadPolicy reads a JSON Policy from path.
func ReadPolicy(path string) (Policy, error) {
	var p Policy
	data, err := os.ReadFile(path)
	if err != nil {
		return p, err
	}
	if err := json.Unmarshal(data, &p); err != nil {
		return p, err
	}
	return p, nil
}

// QuotedExecCommand formats `<exePath> landlock-exec` for `go test -exec`.
func QuotedExecCommand(exePath string) string {
	if strings.ContainsAny(exePath, " \t\n\"'\\") {
		escaped := strings.ReplaceAll(exePath, `\`, `\\`)
		escaped = strings.ReplaceAll(escaped, `"`, `\"`)
		return `"` + escaped + `" ` + ExecFace
	}
	return exePath + " " + ExecFace
}

func cleanAbs(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	return abs
}

func resolveRepoPath(repoAbs, p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	if repoAbs == "" {
		return cleanAbs(p)
	}
	return filepath.Join(repoAbs, filepath.FromSlash(p))
}

func isSubpath(child, parent string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// ReplaceGraph returns the given module roots plus every module directory their
// go.mod files name as a local (filesystem-path) replace target, transitively, in
// first-seen order. Roots are absolute module directories.
func ReplaceGraph(roots []string) []string {
	var out []string
	seen := make(map[string]bool)
	queue := append([]string(nil), roots...)
	for len(queue) > 0 {
		dir := filepath.Clean(queue[0])
		queue = queue[1:]
		if dir == "" || seen[dir] {
			continue
		}
		seen[dir] = true
		out = append(out, dir)
		raw, err := os.ReadFile(filepath.Join(dir, "go.mod"))
		if err != nil {
			continue
		}
		for _, target := range localReplaceTargets(string(raw)) {
			if !filepath.IsAbs(target) {
				target = filepath.Join(dir, target)
			}
			queue = append(queue, filepath.Clean(target))
		}
	}
	return out
}

// localReplaceTargets returns the filesystem-path targets of go.mod replace
// directives, in both the single-line and the block form. A target is a local
// path when it starts with "./", "../" or "/" (the go.mod rule for directories).
func localReplaceTargets(gomod string) []string {
	var targets []string
	inBlock := false
	for _, line := range strings.Split(gomod, "\n") {
		if i := strings.Index(line, "//"); i >= 0 {
			line = line[:i]
		}
		line = strings.TrimSpace(line)
		switch {
		case inBlock && line == ")":
			inBlock = false
			continue
		case line == "replace (":
			inBlock = true
			continue
		case strings.HasPrefix(line, "replace "):
			line = strings.TrimSpace(strings.TrimPrefix(line, "replace "))
		case !inBlock:
			continue
		}
		_, rhs, ok := strings.Cut(line, "=>")
		if !ok {
			continue
		}
		fields := strings.Fields(rhs)
		if len(fields) == 0 {
			continue
		}
		t := strings.Trim(fields[0], "\"")
		if strings.HasPrefix(t, "./") || strings.HasPrefix(t, "../") || strings.HasPrefix(t, "/") {
			targets = append(targets, filepath.FromSlash(t))
		}
	}
	return targets
}

// toolchainConfigGlobs are the mise configuration names the mise shims (go,
// python3, node, just) look for in every directory from the working directory up
// to the filesystem root, including the environment-suffixed and local variants
// (mise.<env>.toml, .mise.local.toml, .config/mise/conf.d, and so on).
var toolchainConfigGlobs = []string{
	"mise*.toml",
	".mise*.toml",
	".miserc*.toml",
	".tool-versions",
	".mise",
	"mise",
	".config/mise*.toml",
	".config/miserc*.toml",
	".config/mise",
}

// ToolchainConfigPaths returns the existing toolchain configuration files and
// directories the mise shims read: those in the directories above repoAbs, and
// mise's user and system configuration (MISE_CONFIG_DIR or the XDG config
// directory's mise/, MISE_GLOBAL_CONFIG_FILE, and /etc/mise), which mise reads on
// every invocation. They are toolchain inputs, never repository paths: a
// configuration file inside the repository is a repository read that a package
// declares in its edges.
func ToolchainConfigPaths(repoAbs string) []string {
	if repoAbs == "" {
		return nil
	}
	var out []string
	userConfig := os.Getenv("MISE_CONFIG_DIR")
	if userConfig == "" {
		if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
			userConfig = filepath.Join(xdg, "mise")
		} else if home, err := os.UserHomeDir(); err == nil && home != "" {
			userConfig = filepath.Join(home, ".config", "mise")
		}
	}
	for _, p := range []string{userConfig, os.Getenv("MISE_GLOBAL_CONFIG_FILE"), "/etc/mise"} {
		if p == "" || !filepath.IsAbs(p) || isSubpath(p, repoAbs) {
			continue
		}
		if _, err := os.Stat(p); err == nil {
			out = append(out, filepath.Clean(p))
		}
	}
	cur := filepath.Dir(repoAbs)
	for {
		for _, pattern := range toolchainConfigGlobs {
			matches, _ := filepath.Glob(filepath.Join(cur, pattern))
			out = append(out, matches...)
		}
		next := filepath.Dir(cur)
		if next == cur {
			break
		}
		cur = next
	}
	return out
}

// deniedRepoToolchainConfigs returns the mise configuration paths at repoAbs that
// exist on disk but are not granted read access by the policy. Putting them in
// MISE_IGNORED_CONFIG_PATHS prevents mise shims (such as go, gofmt, python3) from
// failing with EACCES when walking up through the repo root in shards that do not
// declare mise.toml as a read edge.
func deniedRepoToolchainConfigs(repoAbs string, roSeen, rwSeen map[string]bool) []string {
	if repoAbs == "" {
		return nil
	}
	var out []string
	seen := make(map[string]bool)
	for _, pattern := range toolchainConfigGlobs {
		matches, _ := filepath.Glob(filepath.Join(repoAbs, pattern))
		for _, m := range matches {
			abs := cleanAbs(m)
			if abs == "" || seen[abs] {
				continue
			}
			if pathCoveredBy(abs, roSeen) || pathCoveredBy(abs, rwSeen) {
				continue
			}
			seen[abs] = true
			out = append(out, abs)
		}
	}
	return out
}

func pathCoveredBy(p string, allowed map[string]bool) bool {
	cur := cleanAbs(p)
	for cur != "" {
		if allowed[cur] {
			return true
		}
		next := filepath.Dir(cur)
		if next == cur {
			break
		}
		cur = next
	}
	return false
}

func mergePathList(existing string, extra []string) string {
	var parts []string
	seen := make(map[string]bool)
	for _, entry := range filepath.SplitList(existing) {
		if entry == "" || seen[entry] {
			continue
		}
		seen[entry] = true
		parts = append(parts, entry)
	}
	for _, entry := range extra {
		if entry == "" || seen[entry] {
			continue
		}
		seen[entry] = true
		parts = append(parts, entry)
	}
	return strings.Join(parts, string(os.PathListSeparator))
}

// sandboxCacheEnv names the toolchain cache directories a sandboxed test process
// gets inside its private scratch, keyed by the variable that sets each.
var sandboxCacheEnv = map[string]string{
	"MISE_CACHE_DIR":    "mise-cache",
	"NPM_CONFIG_CACHE":  "npm-cache",
	"YARN_CACHE_FOLDER": "yarn-cache",
	"UV_TOOL_DIR":       "uv-tools",
	"XDG_DATA_HOME":     "xdg-data",
	// The default for every other per-user cache, such as the one the repository's
	// own gate launcher builds its binary into.
	"XDG_CACHE_HOME": "xdg-cache",
}

// ResolveUVCacheDir returns the host uv cache directory from env (UV_CACHE_DIR,
// else $XDG_CACHE_HOME/uv, else $HOME/.cache/uv) before ApplySandboxEnv
// redirects XDG_CACHE_HOME into private scratch.
func ResolveUVCacheDir(env map[string]string) string {
	if v := strings.TrimSpace(env["UV_CACHE_DIR"]); v != "" {
		return v
	}
	if xdg := strings.TrimSpace(env["XDG_CACHE_HOME"]); xdg != "" {
		return filepath.Join(xdg, "uv")
	}
	if home := strings.TrimSpace(env["HOME"]); home != "" {
		return filepath.Join(home, ".cache", "uv")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".cache", "uv")
	}
	return ""
}

// ApplySandboxEnv adjusts a sandboxed test process's environment so the
// toolchain keeps working under the policy. The toolchain caches (mise, npm,
// yarn, uv tools) move into the invocation's private scratch, because the
// shared caches are outside the policy's writable paths and a denied cache
// write either fails the tool or prints warnings into test output.
// UV_CACHE_DIR is pinned to the pre-populated host uv cache (resolved before
// XDG_CACHE_HOME is redirected) because Landlock blocks outbound TCP.
// NODE_EXTRA_CA_CERTS, SSL_CERT_FILE, CURL_CA_BUNDLE, and REQUESTS_CA_BUNDLE
// are dropped: they name files outside the policy, and the policy allows
// loopback TCP only, so no extra certificate authority can matter.
func ApplySandboxEnv(env map[string]string, scratch string) {
	if scratch == "" {
		return
	}
	uvCache := ResolveUVCacheDir(env)
	for name, dir := range sandboxCacheEnv {
		cache := filepath.Join(scratch, dir)
		_ = os.MkdirAll(cache, 0o755)
		env[name] = cache
	}
	if uvCache != "" {
		env["UV_CACHE_DIR"] = uvCache
	}
	env["UV_OFFLINE"] = "1"
	delete(env, "NODE_EXTRA_CA_CERTS")
	delete(env, "SSL_CERT_FILE")
	delete(env, "CURL_CA_BUNDLE")
	delete(env, "REQUESTS_CA_BUNDLE")
	// Git discovery from a test's temporary directory stops at the scratch: when
	// the scratch lies inside another checkout, a fixture that is not a repository
	// must not find (and read) that enclosing checkout.
	if abs, err := filepath.Abs(scratch); err == nil {
		if prev := env["GIT_CEILING_DIRECTORIES"]; prev != "" {
			env["GIT_CEILING_DIRECTORIES"] = prev + string(os.PathListSeparator) + abs
		} else {
			env["GIT_CEILING_DIRECTORIES"] = abs
		}
	}
}

// laneShimDir returns the tillr lane shim directory a PATH entry is the bin/ of,
// or "". The shims on that PATH entry source ../lib/shim-lib.sh and ../config.env
// (the same signature the shim library uses to recognize a shim bin), so the
// whole shim directory is a toolchain input of every command they wrap.
func laneShimDir(pathEntry string) string {
	parent := filepath.Dir(pathEntry)
	for _, marker := range []string{filepath.Join("lib", "shim-lib.sh"), "config.env"} {
		if !isRegularFile(filepath.Join(parent, marker)) {
			return ""
		}
	}
	return parent
}

func isRegularFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular()
}
