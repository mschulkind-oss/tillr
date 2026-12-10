package pihelper

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr/settings"
	"golang.org/x/sys/unix"
)

const (
	buildMover      = "land a fix to yolo-packs/matt or patch/<fork> on trunk, or rerun tillr-run pi-build-agent-dir"
	buildCondition  = "pi-extensions-build-failed"
	keyCacheVersion = 1
)

var (
	baseCommitRe = regexp.MustCompile(`(?m)^base-commit:\s*([0-9a-fA-F]{40})\s*$`)
	findTestTsRe = regexp.MustCompile(`find\s+packages\s+-name\s+['"]?\*\.test\.ts['"]?\s+-type\s+f\s+-delete`)
	piBinRefRe   = regexp.MustCompile(`(/[^"'\s]+/node_modules(?:/\.bin/pi|/@earendil-works/pi-coding-agent))`)
)

// RunBuildAgentDir implements the pi-build-agent-dir face.
func RunBuildAgentDir(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("tillr-run pi-build-agent-dir", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	keyOnly := fs.Bool("key", false, "print only the 12-char content key")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(stdout)
			fs.Usage()
			return 0
		}
		fmt.Fprintf(stderr, "%s: %v\n", buildCondition, err)
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "%s: unexpected argument %q\n", buildCondition, fs.Arg(0))
		return 2
	}

	if err := runBuildAgentDir(*keyOnly, stdout, stderr); err != nil {
		fmt.Fprintf(stderr, "%s: %v\nmover: %s\n", buildCondition, err, buildMover)
		return 1
	}
	return 0
}

type deployedNonMattEntry struct {
	Name       string
	Kind       string
	LinkTarget string
	Path       string
}

type patchedPkg struct {
	Name              string
	Contribution      map[string]any
	SourceKind        string
	SourceRepo        string
	Branch            string
	SeriesRel         string
	PackageSeriesKey  string
	ManifestEntryHash string
}

type buildHeldError struct {
	agentDirsRoot string
	targetKey     string
	err           error
}

func (e *buildHeldError) Error() string { return e.err.Error() }

type keyCacheEntry struct {
	Version          int               `json:"version"`
	RepoRoot         string            `json:"repo_root"`
	TrunkRef         string            `json:"trunk_ref"`
	TrunkSHA         string            `json:"trunk_sha"`
	DeployedDir      string            `json:"deployed_dir"`
	DeployedMtimeSig string            `json:"deployed_mtime_sig"`
	PatchBranches    map[string]string `json:"patch_branches,omitempty"`
	Key              string            `json:"key"`
}

func runBuildAgentDir(keyOnly bool, stdout, stderr io.Writer) error {
	repoRoot, err := resolveRepoRoot()
	if err != nil {
		return err
	}
	trunkRef, trunkSHA, err := resolveTrunkRefAndSHA(repoRoot)
	if err != nil {
		return err
	}
	agentDirsRoot, err := resolveAgentDirsRoot()
	if err != nil {
		return err
	}
	deployedDir, err := resolveDeployedDir()
	if err != nil {
		return err
	}

	deployedSig, err := computeDeployedDirSig(deployedDir)
	if err != nil {
		return err
	}

	if cachedKey, ok := lookupKeyCache(agentDirsRoot, repoRoot, trunkRef, trunkSHA, deployedDir, deployedSig); ok {
		if keyOnly {
			_, err := fmt.Fprintln(stdout, cachedKey)
			return err
		}
		if handled, err := tryServeVerifiedAgentDir(agentDirsRoot, cachedKey, stdout); handled || err != nil {
			return err
		}
	}

	mattRaw, ok := gitShowText(repoRoot, trunkRef, "yolo-packs/matt/pack.json")
	if !ok {
		return errors.New("missing yolo-packs/matt/pack.json on trunk")
	}
	mattPack, err := parseJSONC(mattRaw)
	if err != nil {
		return err
	}

	mattExtTree, err := gitObjHash(repoRoot, trunkRef, "yolo-packs/matt/files/extensions")
	if err != nil {
		return err
	}
	var mattExtNamesList []string
	if mattExtTree != "" {
		mattExtNamesList, err = gitLSTreeNames(repoRoot, trunkRef, "yolo-packs/matt/files/extensions")
		if err != nil {
			return err
		}
	}
	mattExtNames := make(map[string]bool, len(mattExtNamesList))
	for _, n := range mattExtNamesList {
		mattExtNames[n] = true
	}
	nonMattPackNames, err := nonMattPackExtensionNames(repoRoot, trunkRef)
	if err != nil {
		return err
	}
	deployedNonMatt, err := collectDeployedNonMatt(deployedDir, mattExtNames, nonMattPackNames)
	if err != nil {
		return err
	}
	piForksListHash, err := gitObjHash(repoRoot, trunkRef, "bin/pi-forks.list")
	if err != nil {
		return err
	}

	patched, allDecls, err := resolvePatchedPackages(repoRoot, trunkRef, mattPack, deployedDir)
	if err != nil {
		return err
	}
	key, err := computeKey(mattExtTree, allDecls, piForksListHash, patched, deployedNonMatt)
	if err != nil {
		return err
	}

	var patchBranches map[string]string
	for _, p := range patched {
		if p.SourceKind == "branch" && p.Branch != "" {
			if patchBranches == nil {
				patchBranches = make(map[string]string)
			}
			patchBranches[p.Branch] = p.PackageSeriesKey
		}
	}
	_ = saveKeyCache(agentDirsRoot, keyCacheEntry{
		Version:          keyCacheVersion,
		RepoRoot:         repoRoot,
		TrunkRef:         trunkRef,
		TrunkSHA:         trunkSHA,
		DeployedDir:      deployedDir,
		DeployedMtimeSig: deployedSig,
		PatchBranches:    patchBranches,
		Key:              key,
	})

	if keyOnly {
		_, err := fmt.Fprintln(stdout, key)
		return err
	}

	if err := os.MkdirAll(agentDirsRoot, 0o755); err != nil {
		return err
	}
	lockPath := filepath.Join(agentDirsRoot, ".build.lock")
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	defer lockFile.Close()
	if err := unix.Flock(int(lockFile.Fd()), unix.LOCK_EX); err != nil {
		return err
	}

	keyDir := filepath.Join(agentDirsRoot, key)
	verifiedFile := filepath.Join(keyDir, ".verified")
	if raw, err := os.ReadFile(verifiedFile); err == nil && strings.TrimSpace(string(raw)) == key {
		if st, err := os.Stat(filepath.Join(keyDir, "agent")); err == nil && st.IsDir() {
			if err := writeOKState(agentDirsRoot, key, keyDir); err != nil {
				return err
			}
			_, err := fmt.Fprintln(stdout, filepath.Join(keyDir, "agent"))
			return err
		}
	}

	stage := filepath.Join(agentDirsRoot, fmt.Sprintf(".staging-%s-%d", key, os.Getpid()))
	_ = os.RemoveAll(stage)

	buildErr := func() error {
		stageAgent := filepath.Join(stage, "agent")
		if err := os.MkdirAll(stageAgent, 0o755); err != nil {
			return err
		}

		if st, err := os.Stat(deployedDir); err == nil && st.IsDir() {
			entries, err := os.ReadDir(deployedDir)
			if err != nil {
				return err
			}
			for _, entry := range entries {
				name := entry.Name()
				if name == "extensions" || name == "yolo-patched" {
					continue
				}
				if err := os.Symlink(filepath.Join(deployedDir, name), filepath.Join(stageAgent, name)); err != nil {
					return err
				}
			}
		}

		stageExt := filepath.Join(stageAgent, "extensions")
		if err := os.MkdirAll(stageExt, 0o755); err != nil {
			return err
		}
		for _, entry := range deployedNonMatt {
			if err := os.Symlink(entry.Path, filepath.Join(stageExt, entry.Name)); err != nil {
				return err
			}
		}

		if mattExtTree != "" {
			if err := gitArchiveExtract(repoRoot, trunkRef+":yolo-packs/matt/files/extensions", stageExt); err != nil {
				return err
			}
		}

		stagePatched := filepath.Join(stageAgent, "yolo-patched")
		if err := os.MkdirAll(stagePatched, 0o755); err != nil {
			return err
		}
		for _, pkg := range patched {
			pkgCacheDir, err := materializeAndBuildPackage(pkg, repoRoot, trunkRef, agentDirsRoot)
			if err != nil {
				return err
			}
			if err := copyTreeHardlinkOrCopy(pkgCacheDir, filepath.Join(stagePatched, pkg.Name), map[string]bool{".built": true}); err != nil {
				return err
			}
		}

		if err := verifyExtensionsLoad(stageAgent, agentDirsRoot); err != nil {
			return err
		}

		if err := os.WriteFile(filepath.Join(stage, ".verified"), []byte(key+"\n"), 0o644); err != nil {
			return err
		}
		if _, err := os.Stat(keyDir); err == nil {
			if err := os.RemoveAll(keyDir); err != nil {
				return err
			}
		}
		if err := os.Rename(stage, keyDir); err != nil {
			return err
		}
		if err := writeOKState(agentDirsRoot, key, keyDir); err != nil {
			return err
		}
		_, err := fmt.Fprintln(stdout, filepath.Join(keyDir, "agent"))
		return err
	}()

	if buildErr != nil {
		_ = os.RemoveAll(stage)
		if !isTransientBuildFailure(buildErr) {
			if heldErr := writeHeldState(agentDirsRoot, key, buildErr.Error()); heldErr != nil {
				return fmt.Errorf("%w (and recording the held state failed: %v)", buildErr, heldErr)
			}
		}
		return buildErr
	}
	return nil
}

// isTransientBuildFailure reports whether err is a caller-side shim or environment
// refusal rather than a defect in the target extension set on trunk. Such failures
// must not poison durable status.json with a target-wide "held" state.
func isTransientBuildFailure(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, exec.ErrNotFound) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "tillr-shim") ||
		strings.Contains(msg, "node is not on PATH") ||
		strings.Contains(msg, "pi's package index") ||
		strings.Contains(msg, "executable file not found")
}

func stripJSONC(text string) string {
	var out strings.Builder
	out.Grow(len(text))
	n := len(text)
	inStr := false
	escape := false
	inLineComment := false
	inBlockComment := false
	for i := 0; i < n; i++ {
		ch := text[i]
		var nxt byte
		if i+1 < n {
			nxt = text[i+1]
		}
		if inLineComment {
			if ch == '\n' {
				inLineComment = false
				out.WriteByte(ch)
			}
			continue
		}
		if inBlockComment {
			if ch == '*' && nxt == '/' {
				inBlockComment = false
				i++
			} else if ch == '\n' {
				out.WriteByte(ch)
			}
			continue
		}
		if inStr {
			out.WriteByte(ch)
			if escape {
				escape = false
			} else if ch == '\\' {
				escape = true
			} else if ch == '"' {
				inStr = false
			}
			continue
		}
		if ch == '"' {
			inStr = true
			out.WriteByte(ch)
			continue
		}
		if ch == '/' && nxt == '/' {
			inLineComment = true
			i++
			continue
		}
		if ch == '/' && nxt == '*' {
			inBlockComment = true
			i++
			continue
		}
		out.WriteByte(ch)
	}
	return out.String()
}

func parseJSONC(text string) (map[string]any, error) {
	var doc map[string]any
	if err := json.Unmarshal([]byte(stripJSONC(text)), &doc); err != nil {
		return nil, err
	}
	return doc, nil
}

// canonicalJSON encodes v with sorted map keys, no extra whitespace, and
// SetEscapeHTML(false) so it matches Python's json.dumps(..., sort_keys=True, separators=(",", ":")).
func canonicalJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func runGit(repo string, args ...string) (string, string, int, error) {
	cmdArgs := append([]string{"-C", repo}, args...)
	cmd := exec.Command("git", cmdArgs...)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	code := 0
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			code = exitErr.ExitCode()
		} else {
			code = 1
		}
	}
	return outBuf.String(), errBuf.String(), code, err
}

func mustRunGit(repo string, args ...string) (string, error) {
	stdout, stderr, code, err := runGit(repo, args...)
	if code != 0 || err != nil {
		detail := strings.TrimSpace(stderr)
		if detail == "" {
			detail = strings.TrimSpace(stdout)
		}
		if detail == "" && err != nil {
			detail = err.Error()
		}
		return "", fmt.Errorf("git %s failed: %s", strings.Join(args, " "), detail)
	}
	return stdout, nil
}

func resolveRepoRoot() (string, error) {
	if os.Getenv("TILLR_NON_LANDING") == "1" {
		return "", errors.New("non-landing store has no git repository root")
	}
	out, err := exec.Command("git", "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
	if err != nil {
		return "", errors.New("not inside a git repository")
	}
	common := strings.TrimSpace(string(out))
	if common == "" {
		return "", errors.New("not inside a git repository")
	}
	return filepath.Dir(common), nil
}

func resolveTrunkRef(repoRoot string) (string, error) {
	ref, _, err := resolveTrunkRefAndSHA(repoRoot)
	return ref, err
}

func resolveTrunkRefAndSHA(repoRoot string) (string, string, error) {
	cfg, err := settings.Read(repoRoot)
	if err != nil {
		return "", "", fmt.Errorf("read repository settings: %w", err)
	}
	trunkRef := cfg.TrunkRef()
	if out, _, code, _ := runGit(repoRoot, "rev-parse", "--verify", "--quiet", trunkRef); code == 0 && strings.TrimSpace(out) != "" {
		return trunkRef, strings.TrimSpace(out), nil
	}
	return "", "", fmt.Errorf("cannot resolve trunk ref %s in %s", trunkRef, repoRoot)
}

func tryServeVerifiedAgentDir(agentDirsRoot, key string, stdout io.Writer) (bool, error) {
	if err := os.MkdirAll(agentDirsRoot, 0o755); err != nil {
		return false, err
	}
	lockPath := filepath.Join(agentDirsRoot, ".build.lock")
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return false, err
	}
	defer lockFile.Close()
	if err := unix.Flock(int(lockFile.Fd()), unix.LOCK_EX); err != nil {
		return false, err
	}

	keyDir := filepath.Join(agentDirsRoot, key)
	verifiedFile := filepath.Join(keyDir, ".verified")
	if raw, err := os.ReadFile(verifiedFile); err == nil && strings.TrimSpace(string(raw)) == key {
		if st, err := os.Stat(filepath.Join(keyDir, "agent")); err == nil && st.IsDir() {
			if err := writeOKState(agentDirsRoot, key, keyDir); err != nil {
				return false, err
			}
			_, err := fmt.Fprintln(stdout, filepath.Join(keyDir, "agent"))
			return true, err
		}
	}
	return false, nil
}

func keyCachePath(agentDirsRoot, repoRoot, trunkRef, deployedDir string) string {
	id := sha256Hex([]byte(repoRoot + "\x00" + trunkRef + "\x00" + deployedDir))[:16]
	return filepath.Join(agentDirsRoot, ".key-cache-"+id+".json")
}

// computeDeployedDirSig builds a lightweight signature over the deployed agent directory
// entries that affect computeKey: settings.json, extensions/*, and yolo-patched/*.
func computeDeployedDirSig(deployedDir string) (string, error) {
	h := sha256.New()

	settingsPath := filepath.Join(deployedDir, "settings.json")
	if st, err := os.Stat(settingsPath); err == nil {
		fmt.Fprintf(h, "settings\x00%d\x00%d\x00%o\x00", st.Size(), st.ModTime().UnixNano(), st.Mode())
		if raw, rerr := os.ReadFile(settingsPath); rerr == nil {
			h.Write(raw)
		}
		h.Write([]byte{0})
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	} else {
		fmt.Fprint(h, "settings\x00absent\x00")
	}

	extDir := filepath.Join(deployedDir, "extensions")
	if st, err := os.Stat(extDir); err == nil && st.IsDir() {
		fmt.Fprintf(h, "extensions\x00%d\x00", st.ModTime().UnixNano())
		entries, err := os.ReadDir(extDir)
		if err != nil {
			return "", err
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, entry := range entries {
			name := entry.Name()
			p := filepath.Join(extDir, name)
			lst, lerr := os.Lstat(p)
			if lerr != nil {
				fmt.Fprintf(h, "e\x00%s\x00err\x00", name)
				continue
			}
			linkTarget := ""
			if lst.Mode()&os.ModeSymlink != 0 {
				linkTarget, _ = os.Readlink(p)
			}
			isDir := false
			if st2, serr := os.Stat(p); serr == nil && st2.IsDir() {
				isDir = true
			}
			fmt.Fprintf(h, "e\x00%s\x00%o\x00%d\x00%d\x00%t\x00%s\x00",
				name, lst.Mode(), lst.Size(), lst.ModTime().UnixNano(), isDir, linkTarget)
		}
	} else {
		fmt.Fprint(h, "extensions\x00absent\x00")
	}

	patchedDir := filepath.Join(deployedDir, "yolo-patched")
	if st, err := os.Stat(patchedDir); err == nil && st.IsDir() {
		fmt.Fprintf(h, "yolo-patched\x00%d\x00", st.ModTime().UnixNano())
		entries, err := os.ReadDir(patchedDir)
		if err != nil {
			return "", err
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, entry := range entries {
			name := entry.Name()
			p := filepath.Join(patchedDir, name)
			isDir := false
			var mtime int64
			if st2, serr := os.Stat(p); serr == nil {
				isDir = st2.IsDir()
				mtime = st2.ModTime().UnixNano()
			}
			fmt.Fprintf(h, "p\x00%s\x00%t\x00%d\x00", name, isDir, mtime)
		}
	} else {
		fmt.Fprint(h, "yolo-patched\x00absent\x00")
	}

	return hex.EncodeToString(h.Sum(nil)), nil
}

func lookupKeyCache(agentDirsRoot, repoRoot, trunkRef, trunkSHA, deployedDir, deployedSig string) (string, bool) {
	path := keyCachePath(agentDirsRoot, repoRoot, trunkRef, deployedDir)
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	var entry keyCacheEntry
	if err := json.Unmarshal(raw, &entry); err != nil {
		return "", false
	}
	if entry.Version != keyCacheVersion ||
		entry.RepoRoot != repoRoot ||
		entry.TrunkRef != trunkRef ||
		entry.TrunkSHA != trunkSHA ||
		entry.DeployedDir != deployedDir ||
		entry.DeployedMtimeSig != deployedSig ||
		entry.Key == "" {
		return "", false
	}
	if len(entry.PatchBranches) > 0 && !verifyCachedPatchBranches(repoRoot, entry.PatchBranches) {
		return "", false
	}
	return entry.Key, true
}

func verifyCachedPatchBranches(repoRoot string, want map[string]string) bool {
	branches := make([]string, 0, len(want))
	for b := range want {
		branches = append(branches, b)
	}
	sort.Strings(branches)
	args := make([]string, 0, len(branches)+1)
	args = append(args, "rev-parse")
	for _, b := range branches {
		args = append(args, fmt.Sprintf("refs/heads/%s^{commit}", b))
	}
	out, _, code, err := runGit(repoRoot, args...)
	if code != 0 || err != nil {
		return false
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != len(branches) {
		return false
	}
	for i, b := range branches {
		if strings.TrimSpace(lines[i]) != want[b] {
			return false
		}
	}
	return true
}

func saveKeyCache(agentDirsRoot string, entry keyCacheEntry) error {
	path := keyCachePath(agentDirsRoot, entry.RepoRoot, entry.TrunkRef, entry.DeployedDir)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	tmp := filepath.Join(filepath.Dir(path), fmt.Sprintf(".%s.tmp.%d", filepath.Base(path), os.Getpid()))
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func gitShowText(repoRoot, ref, relPath string) (string, bool) {
	out, _, code, _ := runGit(repoRoot, "show", fmt.Sprintf("%s:%s", ref, relPath))
	if code != 0 {
		return "", false
	}
	return out, true
}

// gitObjHash returns the object name of ref:relPath. A path that is absent from the ref
// is "" with no error; any other git failure is returned with git's own words.
func gitObjHash(repoRoot, ref, relPath string) (string, error) {
	out, stderr, code, err := runGit(repoRoot, "rev-parse", "--verify", "--quiet", fmt.Sprintf("%s:%s", ref, relPath))
	if code == 0 {
		return strings.TrimSpace(out), nil
	}
	if code == 1 && strings.TrimSpace(stderr) == "" {
		return "", nil
	}
	return "", gitFailure(err, stderr, "rev-parse", "--verify", "--quiet", fmt.Sprintf("%s:%s", ref, relPath))
}

func gitFailure(err error, stderr string, args ...string) error {
	detail := strings.TrimSpace(stderr)
	if detail == "" && err != nil {
		detail = err.Error()
	}
	return fmt.Errorf("git %s failed: %s", strings.Join(args, " "), detail)
}

func gitLSTreeNames(repoRoot, ref, relPath string) ([]string, error) {
	spec := fmt.Sprintf("%s:%s", ref, relPath)
	out, stderr, code, err := runGit(repoRoot, "ls-tree", "--name-only", spec)
	if code != 0 {
		return nil, gitFailure(err, stderr, "ls-tree", "--name-only", spec)
	}
	var names []string
	for _, line := range strings.Split(out, "\n") {
		if line != "" {
			names = append(names, line)
		}
	}
	return names, nil
}

func gitLSPackJSONs(repoRoot, ref string) ([]string, error) {
	out, stderr, code, err := runGit(repoRoot, "ls-tree", "-r", "--name-only", ref, "--", "yolo-packs")
	if code != 0 {
		return nil, gitFailure(err, stderr, "ls-tree", "-r", "--name-only", ref, "--", "yolo-packs")
	}
	var res []string
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			continue
		}
		parts := strings.Split(line, "/")
		if len(parts) == 3 && parts[0] == "yolo-packs" && parts[2] == "pack.json" {
			res = append(res, line)
		}
	}
	sort.Strings(res)
	return res, nil
}

// resolveAgentDirsRoot returns the agent-directories root the run face passed in
// TILLR_PI_AGENT_DIRS_DIR, or falls back to Tier-2 $TILLR_SCRATCH_DIR/tillr-run/pi-agent-dirs
// when TILLR_PI_AGENT_DIRS_DIR is unset. An explicit empty TILLR_PI_AGENT_DIRS_DIR or both
// unset is a refusal, because a root derived from durable/repository state would not match
// what the adapter reads.
func resolveAgentDirsRoot() (string, error) {
	override, hasOverride := os.LookupEnv("TILLR_PI_AGENT_DIRS_DIR")
	if trimmed := strings.TrimSpace(override); trimmed != "" {
		abs, err := filepath.Abs(trimmed)
		if err != nil {
			return "", fmt.Errorf("agent directories root %q: %w", override, err)
		}
		return abs, nil
	}
	if !hasOverride {
		if scratch := strings.TrimSpace(os.Getenv("TILLR_SCRATCH_DIR")); scratch != "" {
			abs, err := filepath.Abs(filepath.Join(scratch, "tillr-run", "pi-agent-dirs"))
			if err != nil {
				return "", fmt.Errorf("agent directories root under TILLR_SCRATCH_DIR %q: %w", scratch, err)
			}
			return abs, nil
		}
	}
	return "", errors.New("agent directories root not set: TILLR_PI_AGENT_DIRS_DIR is unset or empty; the run face passes it")
}

// resolveDeployedDir returns the deployed agent directory the run face passed in
// TILLR_DEPLOYED_PI_AGENT_DIR. It never falls back to $HOME/.pi/agent.
func resolveDeployedDir() (string, error) {
	override := strings.TrimSpace(os.Getenv("TILLR_DEPLOYED_PI_AGENT_DIR"))
	if override == "" {
		return "", errors.New("agent directory not set: TILLR_DEPLOYED_PI_AGENT_DIR is unset or empty; the run face passes it")
	}
	abs, err := filepath.Abs(override)
	if err != nil {
		return "", fmt.Errorf("agent directory %q: %w", override, err)
	}
	return abs, nil
}

func atomicWriteJSON(path string, data map[string]any) error {
	parent := filepath.Dir(path)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(data); err != nil {
		return err
	}
	tmp := filepath.Join(parent, fmt.Sprintf(".%s.tmp.%d", filepath.Base(path), os.Getpid()))
	if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func copyTreeHardlinkOrCopy(src, dst string, exclude map[string]bool) error {
	return copyTreeHardlinkOrCopyTo(src, dst, exclude, os.Stderr)
}

func copyTreeHardlinkOrCopyTo(src, dst string, exclude map[string]bool, w io.Writer) error {
	if w == nil {
		w = os.Stderr
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if exclude[name] {
			continue
		}
		srcPath := filepath.Join(src, name)
		dstPath := filepath.Join(dst, name)
		typ := entry.Type()
		if typ&os.ModeSymlink != 0 {
			linkTarget, err := os.Readlink(srcPath)
			if err != nil {
				return err
			}
			if err := os.Symlink(linkTarget, dstPath); err != nil {
				return err
			}
		} else if entry.IsDir() {
			if err := copyTreeHardlinkOrCopyTo(srcPath, dstPath, nil, w); err != nil {
				return err
			}
		} else {
			if err := exec.Command("cp", "-al", srcPath, dstPath).Run(); err != nil {
				fmt.Fprintf(w, "pi-build-agent-dir: hardlink %s -> %s failed (%v); copying file instead\n", srcPath, dstPath, err)
				if err := copyFileWithMode(srcPath, dstPath); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func copyFileWithMode(src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func nonMattPackExtensionNames(repoRoot, trunkRef string) (map[string]bool, error) {
	names := make(map[string]bool)
	packs, err := gitLSPackJSONs(repoRoot, trunkRef)
	if err != nil {
		return nil, err
	}
	for _, packRel := range packs {
		parts := strings.Split(packRel, "/")
		if len(parts) < 2 || parts[1] == "matt" {
			continue
		}
		raw, ok := gitShowText(repoRoot, trunkRef, packRel)
		if !ok {
			return nil, fmt.Errorf("cannot read %s on %s", packRel, trunkRef)
		}
		doc, err := parseJSONC(raw)
		if err != nil {
			return nil, fmt.Errorf("parse %s on %s: %w", packRel, trunkRef, err)
		}
		contributes, _ := doc["contributes"].([]any)
		for _, item := range contributes {
			c, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if kind, _ := c["kind"].(string); kind != "files" {
				continue
			}
			into, _ := c["into"].(string)
			const prefix = ".pi/agent/extensions/"
			if strings.HasPrefix(into, prefix) {
				rel := strings.Trim(into[len(prefix):], "/")
				if rel != "" {
					first := strings.SplitN(rel, "/", 2)[0]
					names[first] = true
				}
			}
		}
	}
	return names, nil
}

func collectDeployedNonMatt(deployedDir string, mattExtNames, nonMattPackNames map[string]bool) ([]deployedNonMattEntry, error) {
	extDir := filepath.Join(deployedDir, "extensions")
	st, err := os.Stat(extDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read deployed extensions %s: %w", extDir, err)
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("deployed extensions path %s is not a directory", extDir)
	}
	dirEntries, err := os.ReadDir(extDir)
	if err != nil {
		return nil, fmt.Errorf("read deployed extensions %s: %w", extDir, err)
	}
	var entries []deployedNonMattEntry
	for _, entry := range dirEntries {
		name := entry.Name()
		if mattExtNames[name] {
			continue
		}
		entryPath := filepath.Join(extDir, name)
		statInfo, statErr := os.Stat(entryPath)
		isDir := statErr == nil && statInfo.IsDir()
		if isDir || strings.HasPrefix(name, "yolo-") || nonMattPackNames[name] {
			linkTarget := ""
			if entry.Type()&os.ModeSymlink != 0 {
				target, err := os.Readlink(entryPath)
				if err != nil {
					return nil, fmt.Errorf("read link %s: %w", entryPath, err)
				}
				linkTarget = target
			}
			kind := "file"
			if isDir {
				kind = "dir"
			}
			entries = append(entries, deployedNonMattEntry{
				Name:       name,
				Kind:       kind,
				LinkTarget: linkTarget,
				Path:       entryPath,
			})
		}
	}
	return entries, nil
}

func readDeployedSettingsPackages(deployedDir string) ([]string, error) {
	settingsPath := filepath.Join(deployedDir, "settings.json")
	raw, err := os.ReadFile(settingsPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", settingsPath, err)
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, fmt.Errorf("parse %s: %w", settingsPath, err)
	}
	pkgs, _ := data["packages"].([]any)
	var out []string
	for _, p := range pkgs {
		if s, ok := p.(string); ok {
			out = append(out, s)
		}
	}
	return out, nil
}

func parseBranchFromLocator(locator, defaultName string) string {
	if _, after, ok := strings.Cut(locator, "?ref="); ok {
		branch, _, _ := strings.Cut(after, "&")
		return branch
	}
	return "patch/" + defaultName
}

func resolvePatchedPackages(repoRoot, trunkRef string, mattPack map[string]any, deployedDir string) ([]patchedPkg, []any, error) {
	settingsPackages, err := readDeployedSettingsPackages(deployedDir)
	if err != nil {
		return nil, nil, err
	}
	var patched []patchedPkg
	allDecls := []any{}

	const prefix = ".pi/agent/yolo-patched/"
	contributes, _ := mattPack["contributes"].([]any)
	for _, item := range contributes {
		c, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if kind, _ := c["kind"].(string); kind != "files" {
			continue
		}
		into, _ := c["into"].(string)
		if !strings.HasPrefix(into, prefix) {
			continue
		}
		name := strings.Trim(into[len(prefix):], "/")
		if name == "" {
			continue
		}
		allDecls = append(allDecls, c)

		inDeployed := false
		if st, err := os.Stat(filepath.Join(deployedDir, "yolo-patched", name)); err == nil && st.IsDir() {
			inDeployed = true
		}
		inSettings := false
		for _, p := range settingsPackages {
			if p == name || strings.HasSuffix(p, "/yolo-patched/"+name) {
				inSettings = true
				break
			}
		}
		if !inDeployed && !inSettings {
			continue
		}

		encoded, err := canonicalJSON(c)
		if err != nil {
			return nil, nil, err
		}
		manifestEntryHash := sha256Hex(encoded)

		if patchBranchVal, hasBranch := c["patch_branch"]; hasBranch {
			locator, _ := patchBranchVal.(string)
			branch := parseBranchFromLocator(locator, name)
			// The repository's own ref is the only source: a second clone's copy of the
			// branch is not the series the trunk names.
			out, stderr, code, gitErr := runGit(repoRoot, "rev-parse", "--verify", "--quiet", fmt.Sprintf("refs/heads/%s^{commit}", branch))
			seriesKey := strings.TrimSpace(out)
			if code != 0 || seriesKey == "" {
				if code > 1 || strings.TrimSpace(stderr) != "" {
					return nil, nil, fmt.Errorf("cannot resolve patch branch refs/heads/%s for %s in %s: %w", branch, name, repoRoot, gitFailure(gitErr, stderr, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch))
				}
				return nil, nil, fmt.Errorf("cannot resolve patch branch refs/heads/%s for %s: the ref is missing from %s", branch, name, repoRoot)
			}
			sourceRepo := repoRoot
			patched = append(patched, patchedPkg{
				Name:              name,
				Contribution:      c,
				SourceKind:        "branch",
				SourceRepo:        sourceRepo,
				Branch:            branch,
				PackageSeriesKey:  seriesKey,
				ManifestEntryHash: manifestEntryHash,
			})
		} else if patchesVal, hasPatches := c["patches"]; hasPatches {
			patchesRel := strings.Trim(fmt.Sprint(patchesVal), "/")
			if !strings.HasPrefix(patchesRel, "yolo-packs/") {
				patchesRel = "yolo-packs/matt/" + patchesRel
			}
			seriesKey, err := gitObjHash(repoRoot, trunkRef, patchesRel)
			if err != nil {
				return nil, nil, err
			}
			if seriesKey == "" {
				return nil, nil, fmt.Errorf("cannot resolve patch series %s for %s", patchesRel, name)
			}
			patched = append(patched, patchedPkg{
				Name:              name,
				Contribution:      c,
				SourceKind:        "series",
				SeriesRel:         patchesRel,
				PackageSeriesKey:  seriesKey,
				ManifestEntryHash: manifestEntryHash,
			})
		} else {
			return nil, nil, fmt.Errorf("yolo-patched/%s has neither patch_branch nor patches", name)
		}
	}
	return patched, allDecls, nil
}

func computeKey(mattExtTree string, allDecls []any, piForksListHash string, patched []patchedPkg, deployedNonMatt []deployedNonMattEntry) (string, error) {
	pkgsPayload := make([]any, 0, len(patched))
	for _, p := range patched {
		pkgsPayload = append(pkgsPayload, map[string]any{
			"name":                p.Name,
			"package_series_key":  p.PackageSeriesKey,
			"manifest_entry_hash": p.ManifestEntryHash,
		})
	}
	nonMattPayload := make([]any, 0, len(deployedNonMatt))
	for _, e := range deployedNonMatt {
		nonMattPayload = append(nonMattPayload, map[string]any{
			"name":        e.Name,
			"kind":        e.Kind,
			"link_target": e.LinkTarget,
		})
	}
	payload := map[string]any{
		"matt_extensions_tree": mattExtTree,
		"yolo_patched_decls":   allDecls,
		"pi_forks_list":        piForksListHash,
		"packages":             pkgsPayload,
		"deployed_non_matt":    nonMattPayload,
	}
	encoded, err := canonicalJSON(payload)
	if err != nil {
		return "", err
	}
	return sha256Hex(encoded)[:12], nil
}

func rewriteBuildCmd(cmd, cacheRoot string) string {
	pnpmXDG := filepath.Join(cacheRoot, "pnpm-xdg")
	cmd = strings.ReplaceAll(cmd, "/tmp/pnpm-xdg", pnpmXDG)
	nodeDel := `node -e "const fs=require('fs'),p=require('path');(function w(d){if(!fs.existsSync(d))return;for(const e of fs.readdirSync(d,{withFileTypes:true})){const f=p.join(d,e.name);if(e.isDirectory())w(f);else if(e.isFile()&&e.name.endsWith('.test.ts'))fs.unlinkSync(f)}})('packages')"`
	return findTestTsRe.ReplaceAllString(cmd, nodeDel)
}

func gitArchiveExtract(repoRoot, treeSpec, dst string) error {
	gitCmd := exec.Command("git", "-C", repoRoot, "archive", "--format=tar", treeSpec)
	tarCmd := exec.Command("tar", "-xf", "-", "-C", dst)
	pipe, err := gitCmd.StdoutPipe()
	if err != nil {
		return err
	}
	tarCmd.Stdin = pipe
	var gitErr, tarErr bytes.Buffer
	gitCmd.Stderr = &gitErr
	tarCmd.Stderr = &tarErr
	if err := gitCmd.Start(); err != nil {
		return err
	}
	if err := tarCmd.Start(); err != nil {
		_ = gitCmd.Wait()
		return err
	}
	gErr := gitCmd.Wait()
	tErr := tarCmd.Wait()
	if gErr != nil {
		return fmt.Errorf("git archive %s: %s (%v)", treeSpec, strings.TrimSpace(gitErr.String()), gErr)
	}
	if tErr != nil {
		return fmt.Errorf("tar extract %s: %s (%v)", treeSpec, strings.TrimSpace(tarErr.String()), tErr)
	}
	return nil
}

// checkPackageBuildDeclared refuses a package contribution that names no `build` command
// or no `produces` outputs, unless it declares `"buildless": true`: a package with nothing
// to build says so in its contribution, so a pack that merely forgot the fields is not
// marked built.
func checkPackageBuildDeclared(name string, contribution map[string]any) error {
	if buildless, _ := contribution["buildless"].(bool); buildless {
		return nil
	}
	build, _ := contribution["build"].(string)
	produces, _ := contribution["produces"].([]any)
	var missing []string
	if strings.TrimSpace(build) == "" {
		missing = append(missing, "build")
	}
	if len(produces) == 0 {
		missing = append(missing, "produces")
	}
	if len(missing) > 0 {
		return fmt.Errorf("pack contribution for %s lacks %s; add them, or declare \"buildless\": true if the package has nothing to build", name, strings.Join(missing, " and "))
	}
	return nil
}

func materializeAndBuildPackage(pkg patchedPkg, repoRoot, trunkRef, agentDirsRoot string) (string, error) {
	name := pkg.Name
	pkgKeyBytes, err := canonicalJSON(map[string]any{
		"name":                name,
		"package_series_key":  pkg.PackageSeriesKey,
		"manifest_entry_hash": pkg.ManifestEntryHash,
	})
	if err != nil {
		return "", err
	}
	pkgKey := sha256Hex(pkgKeyBytes)[:16]

	if err := checkPackageBuildDeclared(name, pkg.Contribution); err != nil {
		return "", err
	}

	pkgCacheRoot := filepath.Join(agentDirsRoot, ".pkg-cache")
	pkgCacheDir := filepath.Join(pkgCacheRoot, fmt.Sprintf("%s-%s", name, pkgKey))
	var produces []string
	if rawProd, ok := pkg.Contribution["produces"].([]any); ok {
		for _, p := range rawProd {
			if s, ok := p.(string); ok {
				produces = append(produces, s)
			}
		}
	}

	if st, err := os.Stat(filepath.Join(pkgCacheDir, ".built")); err == nil && !st.IsDir() {
		allExist := true
		for _, p := range produces {
			if _, err := os.Stat(filepath.Join(pkgCacheDir, p)); err != nil {
				allExist = false
				break
			}
		}
		if allExist {
			return pkgCacheDir, nil
		}
	}

	candDir := filepath.Join(agentDirsRoot, ".candidates", name)
	if err := os.MkdirAll(filepath.Dir(candDir), 0o755); err != nil {
		return "", err
	}
	cacheRoot := filepath.Join(agentDirsRoot, ".cache")
	for _, sub := range []string{"npm", "pnpm-xdg/data", "pnpm-xdg/state", "pnpm-xdg/cache", "pnpm-xdg/npm", "pnpm-xdg/store", "xdg-cache", "xdg-data", "xdg-state", "tmp"} {
		if err := os.MkdirAll(filepath.Join(cacheRoot, sub), 0o755); err != nil {
			return "", err
		}
	}

	if pkg.SourceKind == "branch" {
		if _, err := os.Stat(filepath.Join(candDir, ".git")); err != nil {
			_ = os.RemoveAll(candDir)
			if _, err := mustRunGit(filepath.Dir(candDir), "clone", "-q", "--shared", "--no-checkout", pkg.SourceRepo, candDir); err != nil {
				return "", err
			}
		}
		if _, err := mustRunGit(candDir, "fetch", "-q", pkg.SourceRepo, fmt.Sprintf("+refs/heads/%s:refs/heads/%s", pkg.Branch, pkg.Branch)); err != nil {
			return "", err
		}
		if _, err := mustRunGit(candDir, "checkout", "-q", "-f", "--detach"); err != nil {
			return "", err
		}
		if _, err := mustRunGit(candDir, "checkout", "-q", "-f", "-B", "main", fmt.Sprintf("refs/heads/%s", pkg.Branch)); err != nil {
			return "", err
		}
		if _, err := mustRunGit(candDir, "clean", "-qfd"); err != nil {
			return "", err
		}
	} else {
		forksCache := filepath.Join(repoRoot, ".forks", name)
		if _, err := os.Stat(forksCache); err != nil {
			return "", fmt.Errorf("missing shared fork checkout at %s for %s", forksCache, name)
		}
		patchTmp := filepath.Join(cacheRoot, fmt.Sprintf("patches-%s-%d", name, os.Getpid()))
		_ = os.RemoveAll(patchTmp)
		if err := os.MkdirAll(patchTmp, 0o755); err != nil {
			return "", err
		}
		defer os.RemoveAll(patchTmp)

		if err := gitArchiveExtract(repoRoot, fmt.Sprintf("%s:%s", trunkRef, pkg.SeriesRel), patchTmp); err != nil {
			return "", err
		}
		entries, err := os.ReadDir(patchTmp)
		if err != nil {
			return "", err
		}
		var patchFiles []string
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".patch") {
				patchFiles = append(patchFiles, filepath.Join(patchTmp, e.Name()))
			}
		}
		sort.Strings(patchFiles)
		if len(patchFiles) == 0 {
			return "", fmt.Errorf("no .patch files in %s", pkg.SeriesRel)
		}
		firstBytes, err := os.ReadFile(patchFiles[0])
		if err != nil {
			return "", err
		}
		m := baseCommitRe.FindSubmatch(firstBytes)
		if m == nil {
			return "", fmt.Errorf("missing base-commit in %s", filepath.Base(patchFiles[0]))
		}
		baseCommit := string(m[1])
		if _, err := os.Stat(filepath.Join(candDir, ".git")); err != nil {
			_ = os.RemoveAll(candDir)
			if _, err := mustRunGit(filepath.Dir(candDir), "clone", "-q", "--shared", "--no-checkout", forksCache, candDir); err != nil {
				return "", err
			}
		}
		if _, err := mustRunGit(candDir, "fetch", "-q", forksCache); err != nil {
			return "", err
		}
		if _, err := mustRunGit(candDir, "checkout", "-q", "-f", "--detach", baseCommit); err != nil {
			return "", err
		}
		if _, err := mustRunGit(candDir, "clean", "-qfd"); err != nil {
			return "", err
		}
		amArgs := append([]string{"am", "-q"}, patchFiles...)
		if _, err := mustRunGit(candDir, amArgs...); err != nil {
			return "", err
		}
		if _, err := mustRunGit(candDir, "checkout", "-q", "-B", "main"); err != nil {
			return "", err
		}
	}

	buildCmdStr, _ := pkg.Contribution["build"].(string)
	buildCmdStr = strings.TrimSpace(buildCmdStr)
	if buildCmdStr != "" {
		rewritten := rewriteBuildCmd(buildCmdStr, cacheRoot)
		cmd := exec.Command("/bin/sh", "-c", rewritten)
		cmd.Dir = candDir
		env := append(os.Environ(),
			"npm_config_cache="+filepath.Join(cacheRoot, "npm"),
			"NPM_CONFIG_CACHE="+filepath.Join(cacheRoot, "npm"),
			"XDG_CACHE_HOME="+filepath.Join(cacheRoot, "xdg-cache"),
			"XDG_DATA_HOME="+filepath.Join(cacheRoot, "xdg-data"),
			"XDG_STATE_HOME="+filepath.Join(cacheRoot, "xdg-state"),
			"TMPDIR="+filepath.Join(cacheRoot, "tmp"),
		)
		cmd.Env = env
		var outBuf, errBuf bytes.Buffer
		cmd.Stdout = &outBuf
		cmd.Stderr = &errBuf
		if err := cmd.Run(); err != nil {
			detail := strings.TrimSpace(errBuf.String())
			if detail == "" {
				detail = strings.TrimSpace(outBuf.String())
			}
			if detail == "" {
				detail = err.Error()
			}
			return "", fmt.Errorf("build failed for %s: %s", name, detail)
		}
	}

	for _, rel := range produces {
		if _, err := os.Stat(filepath.Join(candDir, rel)); err != nil {
			return "", fmt.Errorf("build for %s did not produce %s", name, rel)
		}
	}

	if err := os.MkdirAll(pkgCacheRoot, 0o755); err != nil {
		return "", err
	}
	pkgStage := filepath.Join(pkgCacheRoot, fmt.Sprintf(".staging-%s-%s-%d", name, pkgKey, os.Getpid()))
	_ = os.RemoveAll(pkgStage)
	if err := copyTreeHardlinkOrCopy(candDir, pkgStage, map[string]bool{".git": true}); err != nil {
		_ = os.RemoveAll(pkgStage)
		return "", err
	}
	if err := os.WriteFile(filepath.Join(pkgStage, ".built"), []byte(pkgKey+"\n"), 0o644); err != nil {
		_ = os.RemoveAll(pkgStage)
		return "", err
	}
	if _, err := os.Stat(pkgCacheDir); err == nil {
		if err := os.RemoveAll(pkgCacheDir); err != nil {
			_ = os.RemoveAll(pkgStage)
			return "", err
		}
	}
	if err := os.Rename(pkgStage, pkgCacheDir); err != nil {
		_ = os.RemoveAll(pkgStage)
		return "", err
	}
	return pkgCacheDir, nil
}

func findPiCodingAgentPkg() string {
	var candidates []string
	whichPi := strings.TrimSpace(os.Getenv("PI_HARNESS_BIN"))
	if whichPi == "" {
		whichPi, _ = exec.LookPath("pi")
	}
	if whichPi != "" {
		if resolved, err := filepath.EvalSymlinks(whichPi); err == nil {
			whichPi = resolved
		}
		parent := filepath.Dir(whichPi)
		grandParent := filepath.Dir(parent)
		candidates = append(candidates,
			filepath.Join(parent, "index.js"),
			filepath.Join(grandParent, "index.js"),
			filepath.Join(parent, "node_modules/@earendil-works/pi-coding-agent/dist/index.js"),
			filepath.Join(grandParent, "lib/node_modules/@earendil-works/pi-coding-agent/dist/index.js"),
			filepath.Join(grandParent, "node_modules/@earendil-works/pi-coding-agent/dist/index.js"),
		)
		if info, err := os.Stat(whichPi); err == nil && !info.IsDir() && info.Size() < 65536 {
			if raw, err := os.ReadFile(whichPi); err == nil {
				for _, match := range piBinRefRe.FindAllString(string(raw), -1) {
					if filepath.Base(match) == "pi" {
						candidates = append(candidates, filepath.Join(filepath.Dir(filepath.Dir(match)), "@earendil-works/pi-coding-agent/dist/index.js"))
					} else {
						candidates = append(candidates, filepath.Join(match, "dist/index.js"))
					}
				}
			}
		}
	}
	home, _ := os.UserHomeDir()
	candidates = append(candidates, filepath.Join(home, ".local/share/pi-fork/node_modules/@earendil-works/pi-coding-agent/dist/index.js"))
	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			return c
		}
	}
	return ""
}

func verifyExtensionsLoad(stageAgent, agentDirsRoot string) error {
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		return fmt.Errorf("cannot verify the extensions load: node is not on PATH (%v)", err)
	}
	pkgIndex := findPiCodingAgentPkg()
	if pkgIndex == "" {
		return errors.New("cannot verify the extensions load: pi's package index (@earendil-works/pi-coding-agent dist/index.js) was not found")
	}
	const script = `
import { pathToFileURL } from "node:url";
import fs from "node:fs";
import path from "node:path";

const pkgIndex = process.argv[1];
const agentDir = process.argv[2];
const m = await import(pathToFileURL(pkgIndex).href);
const paths = [];
const extDir = path.join(agentDir, "extensions");
if (fs.existsSync(extDir)) {
  for (const e of fs.readdirSync(extDir, { withFileTypes: true })) {
    const p = path.join(extDir, e.name);
    if (e.name.endsWith(".ts") || e.name.endsWith(".js")) {
      paths.push(p);
    } else if (e.isDirectory() && (
      fs.existsSync(path.join(p, "index.ts")) ||
      fs.existsSync(path.join(p, "index.js")) ||
      fs.existsSync(path.join(p, "package.json"))
    )) {
      paths.push(p);
    }
  }
}
const patchedDir = path.join(agentDir, "yolo-patched");
if (fs.existsSync(patchedDir)) {
  for (const e of fs.readdirSync(patchedDir, { withFileTypes: true })) {
    if (e.isDirectory()) paths.push(path.join(patchedDir, e.name));
  }
}
const loader = new m.DefaultResourceLoader({
  cwd: agentDir,
  agentDir,
  noExtensions: true,
  noSkills: true,
  noPromptTemplates: true,
  noThemes: true,
  noContextFiles: true,
  additionalExtensionPaths: paths,
});
await loader.reload();
const res = loader.getExtensions();
if (res.errors && res.errors.length > 0) {
  console.error(JSON.stringify(res.errors));
  process.exit(1);
}
process.exit(0);
`
	env := append(os.Environ(), "PI_INSPECTOR=0")
	if os.Getenv("NODE_COMPILE_CACHE") == "" {
		compileCache := filepath.Join(agentDirsRoot, ".cache", "node-compile")
		if err := os.MkdirAll(compileCache, 0o755); err != nil {
			return err
		}
		env = append(env, "NODE_COMPILE_CACHE="+compileCache)
	}
	cmd := exec.Command(nodeBin, "--input-type=module", "-e", script, pkgIndex, stageAgent)
	cmd.Env = env
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(errBuf.String())
		if detail == "" {
			detail = strings.TrimSpace(outBuf.String())
		}
		if detail == "" {
			detail = err.Error()
		}
		return fmt.Errorf("DefaultResourceLoader verification failed: %s", detail)
	}
	return nil
}

func readActiveKey(agentDirsRoot string) (string, error) {
	path := filepath.Join(agentDirsRoot, "current.json")
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		return "", fmt.Errorf("parse %s: %w", path, err)
	}
	k, _ := data["key"].(string)
	return k, nil
}

func writeOKState(agentDirsRoot, key, keyDir string) error {
	agentDir := filepath.Join(keyDir, "agent")
	if err := atomicWriteJSON(filepath.Join(agentDirsRoot, "current.json"), map[string]any{
		"key":       key,
		"agent_dir": agentDir,
		"dir":       keyDir,
	}); err != nil {
		return err
	}
	return atomicWriteJSON(filepath.Join(agentDirsRoot, "status.json"), map[string]any{
		"state":      "ok",
		"condition":  "",
		"active_key": key,
		"target_key": key,
		"mover":      "",
		"detail":     "",
	})
}

func writeHeldState(agentDirsRoot, targetKey, detail string) error {
	activeKey, err := readActiveKey(agentDirsRoot)
	if err != nil {
		return err
	}
	return atomicWriteJSON(filepath.Join(agentDirsRoot, "status.json"), map[string]any{
		"state":      "held",
		"condition":  buildCondition,
		"active_key": activeKey,
		"target_key": targetKey,
		"mover":      buildMover,
		"detail":     detail,
	})
}
