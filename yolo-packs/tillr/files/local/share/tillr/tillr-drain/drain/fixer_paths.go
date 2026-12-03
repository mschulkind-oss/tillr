package drain

import (
	"context"

	"github.com/mschulkind-oss/tillr-drain/internal/fixerloop"
)

// expandFixerPaths replaces directories that contain gate code with their tracked
// descendants at the red revision, not the potentially advanced checkout. The
// ordinary fence filter then excludes only the gate's own files,
// preserving safe sources without granting permission to edit the gate indirectly.
func (l *Loop) expandFixerPaths(ctx context.Context, redSHA string, paths []string) ([]string, error) {
	return fixerloop.ExpandPaths(ctx, redSHA, paths, l.fixerGateCodePaths(), func(ctx context.Context, sha string) (string, error) {
		return l.git(ctx, l.cfg.Root, "ls-tree", "-r", "--name-only", "-z", sha)
	})
}
