package fixerloop

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
)

// ExpandPaths replaces directories that contain gate code with their tracked
// descendants at the red revision, not the potentially advanced checkout. The
// ordinary fence filter then excludes only the gate's own files, preserving safe
// sources without granting permission to edit the gate indirectly. lsTree answers the
// NUL-separated tracked files at redSHA.
func ExpandPaths(ctx context.Context, redSHA string, paths, gatePaths []string, lsTree func(ctx context.Context, redSHA string) (string, error)) ([]string, error) {
	var tracked []string
	var out []string
	for _, path := range paths {
		path = filepath.ToSlash(strings.TrimSpace(path))
		unsafe := filepath.IsAbs(path) || strings.HasPrefix(path, "./")
		for _, part := range strings.Split(path, "/") {
			unsafe = unsafe || part == ".."
		}
		if unsafe || path == "" {
			out = append(out, path)
			continue
		}
		clean := filepath.ToSlash(filepath.Clean(path))
		broad := clean == "."
		for _, gate := range gatePaths {
			broad = broad || strings.HasPrefix(gate, clean+"/")
		}
		if !broad {
			out = append(out, path)
			continue
		}
		if tracked == nil {
			raw, err := lsTree(ctx, redSHA)
			if err != nil {
				return nil, drainmodel.Externalf("expanding trunk fixer watch %s: %v", path, err)
			}
			tracked = strings.Split(raw, "\x00")
		}
		for _, file := range tracked {
			if file != "" && (clean == "." || strings.HasPrefix(file, clean+"/")) {
				out = append(out, file)
			}
		}
	}
	return out, nil
}
