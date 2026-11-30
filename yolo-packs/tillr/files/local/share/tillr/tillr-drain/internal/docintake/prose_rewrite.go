package docintake

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-item/item"
)

func ProseRewriteTask(ctx context.Context, root, id, bodyRef string) (string, error) {
	original := item.ProseRewriteOriginal(id)
	file, _, _ := strings.Cut(bodyRef, "#")
	guide, err := os.ReadFile(filepath.Join(root, ".agents/skills/tillr-prose-style/SKILL.md"))
	if err != nil {
		return "", drainmodel.Externalf("reading prose guide for %s: %v", id, err)
	}
	raw, err := os.ReadFile(filepath.Join(root, file))
	if err != nil {
		return "", drainmodel.Externalf("reading prose rewrite source for %s: %v", id, err)
	}
	report, err := item.Sync(ctx, nil, nil, item.SyncInput{Root: root, Documents: []item.SyncDocument{{Path: file, Content: raw}}, Partial: true})
	if err != nil {
		return "", err
	}
	findings := item.ProseRewriteFindings(report)[original]
	text := fmt.Sprintf("Rewrite only the title and section prose for %s in %s. Do not implement the original work. Keep id, paths, blocked_by and seat unchanged. Keep every criterion's meaning and number; add or remove no criterion.\n\n## Prose guide (whole text)\n\n%s\n\nFindings:\n", original, file, guide)
	for _, n := range findings {
		text += fmt.Sprintf("- %s: %s\n", n.Rule, n.Message)
	}
	if len(findings) == 0 {
		text += "The block now passes the prose check; preserve its contract.\n"
	}
	return text, nil
}

func ValidateProseRewrite(ctx context.Context, itemID, worktree, baseSHA, headSHA, ref string, git Git) (string, error) {
	original := item.ProseRewriteOriginal(itemID)
	file, _, _ := strings.Cut(ref, "#")
	if file == "" {
		return "body_ref: rewrite has no source document", nil
	}
	before, err := git(ctx, worktree, "show", baseSHA+":"+file)
	if err != nil {
		return "", err
	}
	// A deleted document is a named contract refusal, not a Git invocation fault.
	names, err := git(ctx, worktree, "ls-tree", "--name-only", headSHA, "--", file)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(names) == "" {
		return "id: original document removed", nil
	}
	after, err := git(ctx, worktree, "show", headSHA+":"+file)
	if err != nil {
		return "", err
	}
	return item.ValidateProseRewrite(file, original, []byte(before), []byte(after)), nil
}
