package roll

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// PrebuildLaunchers compiles every shared tillr-* program into the launcher cache, so the
// first launch after a roll reuses a binary instead of building one. Each launcher runs in
// TILLR_LAUNCHER_PREBUILD mode from the checkout: it publishes its cache entry and exits
// without running the program. A checkout without the tillr pack has nothing to prebuild.
func PrebuildLaunchers(root string, deps *Deps) error {
	dir := filepath.Join(root, "yolo-packs", "tillr", "programs")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	env := withEnvVar(withEnvVar(os.Environ(), "TILLR_SOURCE_ROOT", root), "TILLR_LAUNCHER_PREBUILD", "1")
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "tillr") {
			continue
		}
		launcher := filepath.Join(dir, entry.Name(), "run")
		if _, err := os.Stat(launcher); err != nil {
			return fmt.Errorf("prebuild %s: %w", entry.Name(), err)
		}
		if _, err := deps.run([]string{launcher}, RunOpts{Dir: root, Env: env}); err != nil {
			return fmt.Errorf("prebuild %s: %w", entry.Name(), err)
		}
	}
	return nil
}

func (d *Deps) prebuildLaunchers(root string) error {
	return PrebuildLaunchers(root, d)
}
