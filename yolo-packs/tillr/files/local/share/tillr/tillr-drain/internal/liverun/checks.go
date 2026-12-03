package liverun

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr/settings"
)

// LiveCheckDecl describes one declared tier: "live" check in [gate] checks_dir.
type LiveCheckDecl struct {
	ID                  string   `json:"id"`
	Label               string   `json:"label"`
	Scope               string   `json:"scope"`
	Tier                string   `json:"tier"`
	Environment         string   `json:"environment"`
	UnavailableExitCode int      `json:"unavailable_exit_code"`
	Reads               []string `json:"reads"`
}

// LoadLiveChecks reads all tier: "live", scope: "tree" check declarations from checksDir
// (falling back to settings.ReadChecksDir(root) when checksDir is empty).
func LoadLiveChecks(root, checksDir string) (map[string]LiveCheckDecl, error) {
	dir := strings.TrimSpace(checksDir)
	if dir == "" {
		configured, err := settings.ReadChecksDir(root)
		if err != nil {
			return nil, fmt.Errorf("reading checks_dir from %s: %w", root, err)
		}
		if configured == "" {
			configured = filepath.Join("tools", "gate", "checks")
		}
		dir = configured
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(root, dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]LiveCheckDecl{}, nil
		}
		return nil, fmt.Errorf("reading checks dir %q: %w", dir, err)
	}
	decls := make(map[string]LiveCheckDecl)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, fmt.Errorf("reading check declaration %s: %w", entry.Name(), err)
		}
		var decl LiveCheckDecl
		if err := json.Unmarshal(raw, &decl); err != nil {
			continue
		}
		if decl.Tier != "live" || decl.Scope != "tree" || decl.ID == "" || decl.Environment == "" {
			continue
		}
		if decl.UnavailableExitCode <= 0 {
			decl.UnavailableExitCode = 75
		}
		decls[decl.ID] = decl
	}
	return decls, nil
}

// CommitTouchesReads reports whether any commit in (fromSHA..toSHA] touched any
// path matching reads (or true if reads is empty, or false if fromSHA == toSHA).
func CommitTouchesReads(ctx context.Context, root, fromSHA, toSHA string, reads []string) (bool, error) {
	if fromSHA == "" || toSHA == "" || fromSHA == toSHA {
		return false, nil
	}
	if len(reads) == 0 {
		return true, nil
	}
	out, err := runGit(ctx, root, "diff", "--name-only", fromSHA+".."+toSHA)
	if err != nil {
		return true, err
	}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		path := strings.TrimSpace(line)
		if path == "" {
			continue
		}
		for _, r := range reads {
			r = strings.TrimSpace(r)
			if r == "" {
				continue
			}
			if strings.HasSuffix(r, "/") && strings.HasPrefix(path, r) {
				return true, nil
			}
			if path == r || strings.HasPrefix(path, r+"/") {
				return true, nil
			}
		}
	}
	return false, nil
}
