package main

import (
	"bytes"
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/testbudgets"
	"github.com/mschulkind-oss/tillr/watch"
)

//go:embed rules/*.toml
var shippedRulesFS embed.FS

const (
	defaultTrunkRef               = "refs/heads/" + settings.DefaultTrunkBranch
	trunkProofCadenceGraceMinutes = 30
)

func configuredTrunkRef(root string) (string, error) {
	if root == "" {
		return defaultTrunkRef, nil
	}
	cfg, err := settings.Read(root)
	if err != nil {
		return "", err
	}
	return cfg.TrunkRef(), nil
}

// configuredTrunkProofLag returns the empty string when the shipped rule's
// default remains in force, or a duration derived from heavy_cadence plus the
// grace needed to start and publish a scheduled proof.
func configuredTrunkProofLag(root string) (string, error) {
	if root == "" {
		return "", nil
	}
	cadence, _, err := testbudgets.ReadHeavyCadenceRepo(root)
	if err != nil {
		return "", err
	}
	if cadence.IntervalMinutes == 0 {
		return "", nil
	}
	const maxInt64 = int64(^uint64(0) >> 1)
	if cadence.IntervalMinutes > maxInt64-trunkProofCadenceGraceMinutes {
		return "", fmt.Errorf("gate policy heavy_cadence.interval_minutes is too large to derive trunk-proof-lag")
	}
	threshold := fmt.Sprintf("%dm", cadence.IntervalMinutes+trunkProofCadenceGraceMinutes)
	if _, err := time.ParseDuration(threshold); err != nil {
		return "", fmt.Errorf("gate policy heavy_cadence.interval_minutes is too large to derive trunk-proof-lag: %w", err)
	}
	return threshold, nil
}

// shippedRulesForRoot returns the embedded shipped rules with repository
// policy defaults resolved against gate-policy.json and .tillr.toml.
func shippedRulesForRoot(root string) (fs.FS, error) {
	trunkRef, err := configuredTrunkRef(root)
	if err != nil {
		return nil, err
	}
	lagThreshold, err := configuredTrunkProofLag(root)
	if err != nil {
		return nil, err
	}
	if trunkRef == defaultTrunkRef && lagThreshold == "" {
		return shippedRulesFS, nil
	}
	return trunkRefFS{base: shippedRulesFS, trunkRef: trunkRef, trunkProofLag: lagThreshold}, nil
}

type trunkRefFS struct {
	base          fs.FS
	trunkRef      string
	trunkProofLag string
}

func (f trunkRefFS) rewrite(name string, data []byte) []byte {
	if filepath.Ext(name) != ".toml" {
		return data
	}
	data = bytes.ReplaceAll(data, []byte(defaultTrunkRef), []byte(f.trunkRef))
	if name == "rules/trunk-proof-lag.toml" && f.trunkProofLag != "" {
		data = bytes.ReplaceAll(data, []byte(`threshold_duration = "95m"`), []byte(`threshold_duration = "`+f.trunkProofLag+`"`))
	}
	return data
}

func (f trunkRefFS) ReadDir(name string) ([]fs.DirEntry, error) {
	return fs.ReadDir(f.base, name)
}

func (f trunkRefFS) ReadFile(name string) ([]byte, error) {
	data, err := fs.ReadFile(f.base, name)
	if err != nil {
		return nil, err
	}
	return f.rewrite(name, data), nil
}

func (f trunkRefFS) Open(name string) (fs.File, error) {
	if filepath.Ext(name) != ".toml" {
		return f.base.Open(name)
	}
	baseFile, err := f.base.Open(name)
	if err != nil {
		return nil, err
	}
	info, err := baseFile.Stat()
	baseFile.Close()
	if err != nil {
		return nil, err
	}
	data, err := f.ReadFile(name)
	if err != nil {
		return nil, err
	}
	return &rewrittenFile{
		Reader: bytes.NewReader(data),
		info:   rewrittenFileInfo{FileInfo: info, size: int64(len(data))},
	}, nil
}

type rewrittenFile struct {
	*bytes.Reader
	info fs.FileInfo
}

func (f *rewrittenFile) Stat() (fs.FileInfo, error) { return f.info, nil }
func (f *rewrittenFile) Close() error               { return nil }

type rewrittenFileInfo struct {
	fs.FileInfo
	size int64
}

func (i rewrittenFileInfo) Size() int64 { return i.size }

func inferRepoRoot(root, storePath string) string {
	if root != "" {
		return root
	}
	if storePath == "" {
		return ""
	}
	absStore, err := filepath.Abs(storePath)
	if err != nil {
		absStore = storePath
	}
	parent := filepath.Dir(absStore)
	if filepath.Base(parent) == ".tillr" {
		return filepath.Dir(parent)
	}
	return ""
}

func loadCLIRules(rulesPath, root, storePath string, noShipped bool) ([]watch.Rule, error) {
	return loadCLIRulesWithOptions(rulesPath, root, storePath, noShipped, watch.RuleLoadOptions{})
}

func loadRuntimeCLIRules(rulesPath, root, storePath string, noShipped bool) ([]watch.Rule, error) {
	return loadCLIRulesWithOptions(rulesPath, root, storePath, noShipped, watch.RuleLoadOptions{AllowUnregisteredKinds: true})
}

type compiledRuleKey struct {
	noShipped     bool
	trunkRef      string
	trunkProofLag string
	repoDir       string
	opts          watch.RuleLoadOptions
}

type compiledRuleEntry struct {
	fingerprint string
	rules       []watch.Rule
}

type compiledRuleCache struct {
	mu      sync.RWMutex
	entries map[compiledRuleKey]compiledRuleEntry
	loads   atomic.Int64
}

var ruleLayerCache = &compiledRuleCache{
	entries: make(map[compiledRuleKey]compiledRuleEntry),
}

func (c *compiledRuleCache) load(key compiledRuleKey, shipped fs.FS, repoDir string) ([]watch.Rule, error) {
	fp, err := ruleDirFingerprint(repoDir)
	if err != nil {
		return nil, err
	}
	c.mu.RLock()
	entry, ok := c.entries[key]
	c.mu.RUnlock()
	if ok && entry.fingerprint == fp {
		return slices.Clone(entry.rules), nil
	}
	rules, err := watch.LoadRuleLayersWithOptions(shipped, repoDir, key.opts)
	if err != nil {
		return nil, err
	}
	c.loads.Add(1)
	c.mu.Lock()
	c.entries[key] = compiledRuleEntry{
		fingerprint: fp,
		rules:       slices.Clone(rules),
	}
	c.mu.Unlock()
	return rules, nil
}

func ruleDirFingerprint(repoDir string) (string, error) {
	if repoDir == "" {
		return "", nil
	}
	var b strings.Builder
	err := filepath.WalkDir(repoDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || filepath.Ext(d.Name()) != ".toml" {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(repoDir, path)
		if err != nil {
			rel = path
		}
		b.WriteString(rel)
		b.WriteByte('\x00')
		b.WriteString(strconv.FormatInt(info.Size(), 10))
		b.WriteByte('\x00')
		b.WriteString(strconv.FormatInt(info.ModTime().UnixNano(), 10))
		b.WriteByte('\n')
		return nil
	})
	if err != nil {
		return "", err
	}
	return b.String(), nil
}

func canonicalRuleDir(repoDir string) string {
	if repoDir == "" {
		return ""
	}
	if abs, err := filepath.Abs(repoDir); err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(repoDir)
}

func loadCLIRulesWithOptions(rulesPath, root, storePath string, noShipped bool, opts watch.RuleLoadOptions) ([]watch.Rule, error) {
	var shipped fs.FS
	var trunkRef string
	var trunkProofLag string
	if !noShipped {
		var err error
		inferred := inferRepoRoot(root, storePath)
		trunkRef, err = configuredTrunkRef(inferred)
		if err != nil {
			return nil, err
		}
		trunkProofLag, err = configuredTrunkProofLag(inferred)
		if err != nil {
			return nil, err
		}
		shipped, err = shippedRulesForRoot(inferred)
		if err != nil {
			return nil, err
		}
	}
	repoDir, err := repoRulesDir(rulesPath, root, storePath)
	if err != nil {
		return nil, err
	}
	if noShipped && repoDir == "" {
		return nil, fmt.Errorf("--no-shipped-rules requires --rules or an existing <root>/config/tillr/watch directory")
	}
	key := compiledRuleKey{
		noShipped:     noShipped,
		trunkRef:      trunkRef,
		trunkProofLag: trunkProofLag,
		repoDir:       canonicalRuleDir(repoDir),
		opts:          opts,
	}
	return ruleLayerCache.load(key, shipped, repoDir)
}

// repoRulesDir answers the repository rules directory: --rules, else the
// <root>/config/tillr/watch directory when it exists, else empty.
func repoRulesDir(rulesPath, root, storePath string) (string, error) {
	if rulesPath != "" {
		info, err := os.Stat(rulesPath)
		if err != nil {
			return "", err
		}
		if !info.IsDir() {
			return "", fmt.Errorf("%s: rules path must be a directory", rulesPath)
		}
		return rulesPath, nil
	}
	inferred := inferRepoRoot(root, storePath)
	if inferred == "" {
		return "", nil
	}
	candidate := filepath.Join(inferred, "config", "tillr", "watch")
	info, err := os.Stat(candidate)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s: rules path must be a directory", candidate)
	}
	return candidate, nil
}
