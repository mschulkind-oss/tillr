package main

import (
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/mschulkind-oss/tillr/watch"
)

//go:embed rules/*.toml
var shippedRulesFS embed.FS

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

func loadCLIRulesWithOptions(rulesPath, root, storePath string, noShipped bool, opts watch.RuleLoadOptions) ([]watch.Rule, error) {
	var shipped fs.FS
	if !noShipped {
		shipped = shippedRulesFS
	}
	repoDir, err := repoRulesDir(rulesPath, root, storePath)
	if err != nil {
		return nil, err
	}
	if noShipped && repoDir == "" {
		return nil, fmt.Errorf("--no-shipped-rules requires --rules or an existing <root>/config/tillr/watch directory")
	}
	return watch.LoadRuleLayersWithOptions(shipped, repoDir, opts)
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
