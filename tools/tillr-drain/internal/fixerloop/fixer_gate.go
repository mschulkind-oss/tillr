package fixerloop

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr/disabledtests"
	"github.com/mschulkind-oss/tillr/settings"
)

// DisabledListAt reads the list at commit:path. A path absent at the commit is an empty
// list, as disabledtests.Load treats a missing file.
func DisabledListAt(ctx context.Context, dir, commit, path string) (disabledtests.List, error) {
	var listed, lsErr bytes.Buffer
	ls := exec.CommandContext(ctx, "git", "-C", dir, "ls-tree", "--name-only", commit, "--", path)
	ls.Stdout, ls.Stderr = &listed, &lsErr
	if err := ls.Run(); err != nil {
		return disabledtests.List{}, fmt.Errorf("git ls-tree %s: %v: %s", boundary.ShortSHA(commit), err, strings.TrimSpace(lsErr.String()))
	}
	if strings.TrimSpace(listed.String()) != path {
		return disabledtests.List{Version: disabledtests.Version}, nil
	}
	var stdout, stderr bytes.Buffer
	show := exec.CommandContext(ctx, "git", "-C", dir, "show", commit+":"+path)
	show.Stdout, show.Stderr = &stdout, &stderr
	if err := show.Run(); err != nil {
		return disabledtests.List{}, fmt.Errorf("git show %s:%s: %v: %s", boundary.ShortSHA(commit), path, err, strings.TrimSpace(stderr.String()))
	}
	return disabledtests.Parse(stdout.Bytes())
}

// RemovedSelectors returns the entries of the disabled list at base that the list at
// head no longer holds, in the base list's order. The list path is the trunk's own
// `[gate] disabled_tests`, so a candidate that deletes or moves the file removes every
// entry.
func RemovedSelectors(ctx context.Context, root, baseSHA, headSHA string) ([]string, error) {
	cfg, err := settings.Read(root)
	if err != nil {
		return nil, err
	}
	path := filepath.ToSlash(cfg.DisabledTestsPath())
	base, err := DisabledListAt(ctx, root, baseSHA, path)
	if err != nil {
		return nil, fmt.Errorf("disabled-test list at base %s: %w", boundary.ShortSHA(baseSHA), err)
	}
	if len(base.Disabled) == 0 {
		return nil, nil
	}
	head, err := DisabledListAt(ctx, root, headSHA, path)
	if err != nil {
		return nil, fmt.Errorf("disabled-test list at head %s: %w", boundary.ShortSHA(headSHA), err)
	}
	kept := make(map[string]bool, len(head.Disabled))
	for _, e := range head.Disabled {
		kept[e.Selector] = true
	}
	var removed []string
	for _, e := range base.Disabled {
		if !kept[e.Selector] {
			removed = append(removed, e.Selector)
		}
	}
	return removed, nil
}
