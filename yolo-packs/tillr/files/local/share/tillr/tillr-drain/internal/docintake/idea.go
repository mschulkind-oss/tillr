// Architecture and invariants: docs/reference/observatory-actions.md
package docintake

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// IdeaIntake is a saved idea's intake row.
type IdeaIntake struct {
	Path, Hash, Intake string
	Size               int
}

func ReadIdeaIntake(r *store.Reader, id string) (*IdeaIntake, error) {
	var exists int
	if err := r.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='idea_intake'`).Scan(&exists); err != nil {
		return nil, err
	}
	if exists == 0 {
		return nil, nil
	}
	v := &IdeaIntake{}
	err := r.QueryRow(`SELECT words_path,words_hash,words_size,intake_path FROM idea_intake WHERE item_id=?`, id).Scan(&v.Path, &v.Hash, &v.Size, &v.Intake)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !filepath.IsLocal(v.Path) || filepath.ToSlash(filepath.Clean(v.Path)) != v.Path {
		return nil, fmt.Errorf("invalid idea words path for %s: %q", id, v.Path)
	}
	return v, nil
}

type IdeaIntakeResult struct {
	Intake *IdeaIntake
	Err    error
}

func ReadAllIdeaIntakes(r *store.Reader) (map[string]IdeaIntakeResult, error) {
	var exists int
	if err := r.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='idea_intake'`).Scan(&exists); err != nil {
		return nil, err
	}
	if exists == 0 {
		return nil, nil
	}
	rows, err := r.Query(`SELECT item_id,words_path,words_hash,words_size,intake_path FROM idea_intake`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]IdeaIntakeResult{}
	for rows.Next() {
		var id string
		v := &IdeaIntake{}
		if err := rows.Scan(&id, &v.Path, &v.Hash, &v.Size, &v.Intake); err != nil {
			return nil, err
		}
		if !filepath.IsLocal(v.Path) || filepath.ToSlash(filepath.Clean(v.Path)) != v.Path {
			out[id] = IdeaIntakeResult{Err: fmt.Errorf("invalid idea words path for %s: %q", id, v.Path)}
			continue
		}
		out[id] = IdeaIntakeResult{Intake: v}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func IdeaIntakeFor(ctx context.Context, path, id string) (*IdeaIntake, error) {
	s, err := store.OpenRead(ctx, path)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	var v *IdeaIntake
	err = s.ReadTx(ctx, func(r *store.Reader) error { var err error; v, err = ReadIdeaIntake(r, id); return err })
	return v, err
}

func IdeaTask(ctx context.Context, root, storePath, id string) (string, []byte, error) {
	v, err := IdeaIntakeFor(ctx, storePath, id)
	if err != nil || v == nil {
		return "", nil, err
	}
	raw, err := os.ReadFile(v.Intake)
	if err != nil {
		return "", nil, drainmodel.Externalf("reading saved idea %s: %v", id, err)
	}
	if len(raw) != v.Size || fmt.Sprintf("%x", sha256.Sum256(raw)) != v.Hash {
		return "", nil, drainmodel.Externalf("saved idea %s differs from intake hash", id)
	}
	guide, err := os.ReadFile(filepath.Join(root, ".agents/skills/tillr-prose-style/SKILL.md"))
	if err != nil {
		return "", nil, drainmodel.Externalf("reading prose guide for %s: %v", id, err)
	}
	return fmt.Sprintf(`Design this saved idea; do not implement the work it asks for.

Words path: %s

1. Copy the words into the tree at the words path, unchanged.
2. Decide what the words ask for, and write it as item blocks. Each block has a title, a paragraph that leads with why, criteria, and from="%s".
3. Write a design document, in the house form, when the work needs decisions recorded. Route it from a roadmap.
4. File every decision that is the owner's as an open question in that document. Do not wait and do not guess: a vague idea becomes a short document that holds only its questions.

When the owner must answer, put one design-seat item block in the document's closing section to settle the document and cut it into build items. It must carry from="%s", so it stands in this idea's place and waits on that document's questions. Do not rename or retitle this idea's own item: the idea lands once, and its outcomes are new items.

Prose guide (whole text):

%s

The owner's words follow at the very end of this brief in a byte-counted section. Every byte after that section's heading, through the end of the file, is the saved text. Copy those bytes exactly, including line endings and any literal template braces.`, v.Path, id, id, guide), raw, nil
}

// Validate pinned blobs, never loose worktree files. Existing source-marked items
// (including a moved block) are not work produced by this turn.
func ValidateIdea(ctx context.Context, storePath, itemID, worktree, baseSHA, headSHA string, git Git) (string, error) {
	v, err := IdeaIntakeFor(ctx, storePath, itemID)
	if err != nil || v == nil {
		return "", err
	}
	listing, err := git(ctx, worktree, "ls-tree", "-z", headSHA, "--", v.Path)
	if err != nil {
		return "", err
	}
	if listing == "" {
		return runhistory.RefusalWordsMissing + ": " + v.Path, nil
	}
	if !strings.HasPrefix(listing, "100644 blob ") && !strings.HasPrefix(listing, "100755 blob ") {
		return runhistory.RefusalWordsAltered + ": words path is not a regular file: " + v.Path, nil
	}
	raw, err := git(ctx, worktree, "show", headSHA+":"+v.Path)
	if err != nil {
		return "", err
	}
	if len(raw) != v.Size || fmt.Sprintf("%x", sha256.Sum256([]byte(raw))) != v.Hash {
		return runhistory.RefusalWordsAltered + ": " + v.Path, nil
	}
	before, err := IdeaBlocksAt(ctx, git, worktree, baseSHA, "")
	if err != nil {
		return "", err
	}
	// Private requests may already exist without a declaration in the base.
	// They too are old identities, not new items produced by this turn.
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return "", err
	}
	defer s.Close()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT item_id FROM items`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			before[id] = true
		}
		return rows.Err()
	}); err != nil {
		return "", err
	}
	after, err := IdeaBlocksAt(ctx, git, worktree, headSHA, itemID)
	if err != nil {
		return "", err
	}
	for id := range after {
		if id != itemID && !before[id] {
			return "", nil
		}
	}
	return runhistory.RefusalIdeaNoOutcome + ": no new item block carries from=" + itemID, nil
}

func IdeaBlocksAt(ctx context.Context, git Git, worktree, sha, from string) (map[string]bool, error) {
	names, err := git(ctx, worktree, "ls-tree", "-r", "--name-only", "-z", sha, "--", "docs/")
	if err != nil {
		return nil, err
	}
	ids := map[string]bool{}
	for _, name := range strings.Split(names, "\x00") {
		if !strings.HasSuffix(name, ".md") {
			continue
		}
		raw, err := git(ctx, worktree, "show", sha+":"+name)
		if err != nil {
			return nil, err
		}
		found := item.BlocksFrom(name, from, []byte(raw))
		if from == "" {
			found = item.DefinitionBlockIDs(name, []byte(raw))
		}
		for _, id := range found {
			ids[id] = true
		}
	}
	return ids, nil
}
