package main

import (
	"context"
	"maps"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/hostedci"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

// readHostedCIStore reads recorded hosted CI target state from the store without
// touching the filesystem or spawning git subprocesses, so it is safe inside ReadTx.
func readHostedCIStore(ctx context.Context, r *store.Reader) ([]hostedci.Target, error) {
	return hostedci.Read(ctx, r, "")
}

// enrichHostedCI merges configured [[ci.target]] entries from root and computes
// in-flight commit counts via git outside any SQLite ReadTx.
func enrichHostedCI(ctx context.Context, root string, stored []hostedci.Target) []hostedci.Target {
	if root == "" {
		return stored
	}
	configured := map[string]settings.CITarget{}
	if s, err := settings.Read(root); err == nil {
		for _, t := range s.CI.Targets {
			configured[t.Name] = t
		}
	}
	byName := map[string]hostedci.Target{}
	for _, t := range stored {
		byName[t.Target] = t
	}
	names := map[string]bool{}
	for name := range byName {
		names[name] = true
	}
	for name := range configured {
		names[name] = true
	}
	if len(names) == 0 {
		return nil
	}
	out := make([]hostedci.Target, 0, len(names))
	for _, name := range slices.Sorted(maps.Keys(names)) {
		t, ok := byName[name]
		if !ok {
			t = hostedci.Target{Target: name}
		}
		cfg, isConfigured := configured[name]
		t.Configured = isConfigured
		if cfg.PublishedRef != "" {
			t.PublishedRef = cfg.PublishedRef
		}
		if isConfigured {
			t.InFlight = hostedCIUnsettledCommits(ctx, root, cfg, t.CommitSHA)
		}
		out = append(out, t)
	}
	return out
}

func hostedCIGitDir(root string, target settings.CITarget) string {
	switch {
	case target.GitDir == "":
		return root
	case filepath.IsAbs(target.GitDir):
		return target.GitDir
	}
	return filepath.Join(root, target.GitDir)
}

func hostedCIUnsettledCommits(ctx context.Context, root string, target settings.CITarget, lastSHA string) *int {
	tipOut, err := exec.CommandContext(ctx, "git", "-C", hostedCIGitDir(root, target),
		"rev-parse", "--verify", "--quiet", target.PublishedRef+"^{commit}").Output()
	if err != nil {
		return nil
	}
	tip := strings.TrimSpace(string(tipOut))
	if tip == "" {
		return nil
	}
	if lastSHA == "" || lastSHA == tip {
		n := 0
		if lastSHA == "" {
			n = 1
		}
		return &n
	}
	out, err := exec.CommandContext(ctx, "git", "-C", hostedCIGitDir(root, target),
		"rev-list", "--count", lastSHA+".."+tip).Output()
	if err != nil {
		return nil
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		return nil
	}
	return &n
}
