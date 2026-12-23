package roll

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	// ProofCacheFile holds the content-addressed per-module proof cache beside the live bin directory.
	ProofCacheFile = "roll-proof-cache.json"
	// RollProofFile holds the proof summary of the currently rolled revision beside the live bin directory.
	RollProofFile = "roll-proof.json"
)

// CachedModuleProof records that a module, closed over its local replace dependencies,
// passed at one content hash.
type CachedModuleProof struct {
	TreeHash    string       `json:"tree_hash"`
	PassedTests int          `json:"passed_tests"`
	Revision    string       `json:"revision"`
	Timestamp   int64        `json:"timestamp"`
	FailedTests []FailedTest `json:"failed_tests,omitempty"`
}

// FailedTest identifies a leaf test that failed in one package of a module.
type FailedTest struct {
	Package string `json:"package"`
	Test    string `json:"test"`
}

// ProofCache maps module name to its last passing proof.
type ProofCache map[string]CachedModuleProof

// RollProof summarises which modules passed for a rolled revision. Partial is true when
// the revision was rolled with failing modules by the ratchet rule.
type RollProof struct {
	Revision         string         `json:"revision"`
	PassedModules    []string       `json:"passed_modules"`
	FailedModules    []string       `json:"failed_modules"`
	TotalPassedTests int            `json:"total_passed_tests"`
	Partial          bool           `json:"partial"`
	TestsByModule    map[string]int `json:"passed_tests_by_module,omitempty"`
	Timestamp        int64          `json:"timestamp,omitempty"`
}

func readJSONFile(p string, v any) error {
	data, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

// writeJSONAtomic writes v to p through a temp file and rename.
func writeJSONAtomic(p string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), filepath.Base(p)+".tmp-")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(append(data, '\n'))
	cerr := tmp.Close()
	if err := errors.Join(werr, cerr); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), p); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return nil
}

// LoadProofCache reads the cache; a missing or unreadable file is an empty cache.
func LoadProofCache(live string) ProofCache {
	cache := ProofCache{}
	if err := readJSONFile(filepath.Join(filepath.Dir(live), ProofCacheFile), &cache); err != nil || cache == nil {
		return ProofCache{}
	}
	return cache
}

// SaveProofCache writes the cache atomically.
func SaveProofCache(live string, cache ProofCache) error {
	return writeJSONAtomic(filepath.Join(filepath.Dir(live), ProofCacheFile), cache)
}

// LoadRollProof reads the proof of the currently rolled revision, or nil when absent.
func LoadRollProof(live string) *RollProof {
	var p RollProof
	if err := readJSONFile(filepath.Join(filepath.Dir(live), RollProofFile), &p); err != nil {
		return nil
	}
	return &p
}

// SaveRollProof writes the rolled-revision proof atomically.
func SaveRollProof(live string, p RollProof) error {
	p.Timestamp = time.Now().Unix()
	return writeJSONAtomic(filepath.Join(filepath.Dir(live), RollProofFile), p)
}

var replaceLocalRe = regexp.MustCompile(`=>\s*(\.{1,2}(?:/[^\s]*)?)\s*(?://.*)?$`)

// localReplaceDirs returns the repo-relative directories that go.mod in relDir replaces
// with local paths.
func localReplaceDirs(source, relDir string) []string {
	data, err := os.ReadFile(filepath.Join(source, filepath.FromSlash(relDir), "go.mod"))
	if err != nil {
		return nil
	}
	var dirs []string
	for _, line := range strings.Split(string(data), "\n") {
		m := replaceLocalRe.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		rel := path.Clean(path.Join(relDir, m[1]))
		if rel == "." || strings.HasPrefix(rel, "..") {
			continue
		}
		dirs = append(dirs, rel)
	}
	return dirs
}

// ModuleHash returns a content hash of the module's tree at tip plus the trees of every
// directory in its local replace closure, read with `git rev-parse tip:<dir>`.
// It returns "" when any tree cannot be read, which disables caching for the module.
func ModuleHash(root, source, tip, module string, deps *Deps) string {
	start := "tools/" + module
	seen := map[string]bool{}
	queue := []string{start}
	for len(queue) > 0 {
		dir := queue[0]
		queue = queue[1:]
		if seen[dir] {
			continue
		}
		seen[dir] = true
		queue = append(queue, localReplaceDirs(source, dir)...)
	}
	dirs := make([]string, 0, len(seen))
	for d := range seen {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	h := sha256.New()
	for _, d := range dirs {
		tree, err := deps.git(root, "rev-parse", tip+":"+d)
		if err != nil || tree == "" {
			return ""
		}
		fmt.Fprintf(h, "%s=%s\n", d, tree)
	}
	return hex.EncodeToString(h.Sum(nil))
}

var testFuncRe = regexp.MustCompile(`(?m)^func (?:Test|Fuzz)[A-Za-z0-9_]*\(`)

// CountDeclaredTests counts the Test and Fuzz functions declared in a module's _test.go files.
// A passing module is credited with this count.
func CountDeclaredTests(moduleDir string) int {
	total := 0
	_ = filepath.WalkDir(moduleDir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if d.Name() == "node_modules" || d.Name() == ".git" {
				return filepath.SkipDir
			}
			if filepath.Base(moduleDir) == sharedTillrModule && p == filepath.Join(moduleDir, "scenario") {
				return filepath.SkipDir
			}
		}
		if !d.IsDir() && strings.HasSuffix(p, "_test.go") {
			if data, rerr := os.ReadFile(p); rerr == nil {
				total += len(testFuncRe.FindAll(data, -1))
			}
		}
		return nil
	})
	return total
}

// DecideRatchet applies the partial-delivery rule. It returns whether the candidate may roll
// and a short reason. A candidate with no failing modules always rolls. One with failures rolls
// only when no module that passed in the rolled proof now fails and it passes strictly more
// modules or strictly more tests than the rolled proof (or, with no rolled proof, passes at least one module).
func DecideRatchet(prior *RollProof, cand RollProof) (bool, string) {
	if len(cand.FailedModules) == 0 {
		return true, "all modules pass"
	}
	if prior == nil {
		if len(cand.PassedModules) > 0 {
			return true, "no rolled proof; at least one module passes"
		}
		return false, "no module passes"
	}
	failed := map[string]bool{}
	for _, m := range cand.FailedModules {
		failed[m] = true
	}
	var regressed []string
	for _, m := range prior.PassedModules {
		if failed[m] {
			regressed = append(regressed, m)
		}
	}
	if len(regressed) > 0 {
		return false, "regressed modules that passed in the rolled revision: " + strings.Join(regressed, ", ")
	}
	if len(cand.PassedModules) > len(prior.PassedModules) || cand.TotalPassedTests > prior.TotalPassedTests {
		return true, fmt.Sprintf("improves on rolled revision (%d modules / %d tests vs %d / %d)",
			len(cand.PassedModules), cand.TotalPassedTests, len(prior.PassedModules), prior.TotalPassedTests)
	}
	return false, fmt.Sprintf("no improvement on rolled revision (%d modules / %d tests vs %d / %d)",
		len(cand.PassedModules), cand.TotalPassedTests, len(prior.PassedModules), prior.TotalPassedTests)
}

func (p *RollProof) testsFor(module string) (int, bool) {
	if p == nil {
		return 0, false
	}
	n, ok := p.TestsByModule[module]
	return n, ok
}
