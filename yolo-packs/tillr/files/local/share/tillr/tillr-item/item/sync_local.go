// Architecture and invariants: docs/reference/tillr-queue-persistence.md
package item

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr/settings"
	"github.com/pelletier/go-toml/v2"
)

const localSyncConfigPath = ".tillr/local.toml"

type localSyncOverlay struct {
	Sync struct {
		Roadmaps   []string `toml:"roadmaps"`
		DesignDirs []string `toml:"design_dirs"`
	} `toml:"sync"`
}

// ReadSyncSettings loads [sync] settings from <root>/.tillr.toml and overlays any
// non-empty [sync] override fields from an untracked <root>/.tillr/local.toml when
// present. Absent .tillr/local.toml is a clean no-op; unreadable or invalid TOML
// returns an error.
func ReadSyncSettings(root string) (settings.Sync, error) {
	cfg, err := settings.Read(root)
	if err != nil {
		return settings.Sync{}, err
	}
	syncCfg := cfg.Sync
	if root == "" {
		return syncCfg, nil
	}

	localPath := filepath.Join(root, filepath.FromSlash(localSyncConfigPath))
	raw, err := os.ReadFile(localPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return syncCfg, nil
		}
		return settings.Sync{}, fmt.Errorf("%s: expected a readable settings file: %w", localPath, err)
	}

	var overlay localSyncOverlay
	if err := toml.Unmarshal(raw, &overlay); err != nil {
		return settings.Sync{}, fmt.Errorf("%s: expected valid TOML: %w", localPath, err)
	}

	if len(overlay.Sync.Roadmaps) > 0 {
		syncCfg.Roadmaps = append([]string(nil), overlay.Sync.Roadmaps...)
	}
	if len(overlay.Sync.DesignDirs) > 0 {
		normalized := make([]string, 0, len(overlay.Sync.DesignDirs))
		for _, p := range overlay.Sync.DesignDirs {
			if d := normalizeLocalDesignDir(p); d != "" {
				normalized = append(normalized, d)
			}
		}
		if len(normalized) > 0 {
			syncCfg.DesignDirs = normalized
			syncCfg.DesignDirsSet = true
		}
	}
	return syncCfg, nil
}

func normalizeLocalDesignDir(raw string) string {
	d := strings.TrimSpace(filepath.ToSlash(raw))
	if d == "" {
		return ""
	}
	d = filepath.ToSlash(filepath.Clean(d))
	if d == "." || d == "/" {
		return ""
	}
	return strings.TrimSuffix(d, "/") + "/"
}
