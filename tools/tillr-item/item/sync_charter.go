package item

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os/exec"
	"strings"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/heavy"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	// CharterRelPath is the optional repository charter declaration read strictly
	// from the committed trunk ref during sync.
	CharterRelPath = "config/tillr/charter.json"
	// CharterSyncErrorMetaKey stores the active charter-sync-failed detail in meta
	// so the drain and `why` surface it as a loop-wide hold until repaired.
	CharterSyncErrorMetaKey = "charter.sync.error"
	// RuleCharterSyncFailed is the sync finding rule emitted when trunk
	// config/tillr/charter.json fails validation or occupied-state checks.
	RuleCharterSyncFailed = "charter-sync-failed"
)

// syncCharter reads config/tillr/charter.json strictly from trunkRef (defaulting
// to refs/heads/main) and syncs it into the canonical meta['store.charter'] key.
// Readers retain support for old meta['store.definition'] rows. Absent files leave
// the store on its current/embedded charter. Malformed declarations or
// OccupiedStatesError leave the stored charter untouched, record the error
// in meta['charter.sync.error'] (when tx != nil), and return a charter-sync-failed note.
func syncCharter(ctx context.Context, r *store.Reader, tx *store.Tx, root, trunkRef string) (*SyncNote, error) {
	if strings.TrimSpace(root) == "" {
		return nil, nil
	}
	if strings.TrimSpace(trunkRef) == "" {
		trunkRef = "refs/heads/main"
	}
	commonDir, trunkSHA, fastOK := itemResolveLooseRefFast(root, trunkRef)
	hasCharter := false
	if fastOK {
		if has, cached := cachedCommitHasPath(commonDir, trunkSHA, CharterRelPath); cached {
			if !has {
				if tx != nil {
					if _, err := tx.Exec(`DELETE FROM meta WHERE key = ?`, CharterSyncErrorMetaKey); err != nil {
						return nil, Internalf("clearing charter sync error: %v", err)
					}
				}
				return nil, nil
			}
			hasCharter = true
		}
	}
	if !hasCharter {
		var lsOut []byte
		var lsErr error
		if fastOut, ferr, handled := heavy.RevParseFast(root, "ls-tree", "-z", trunkRef, "--", CharterRelPath); handled {
			lsOut, lsErr = []byte(fastOut), ferr
		} else {
			lsCmd := exec.CommandContext(ctx, "git", "-C", root, "ls-tree", "-z", trunkRef, "--", CharterRelPath)
			lsOut, lsErr = lsCmd.Output()
		}
		if lsErr != nil || len(bytes.TrimSpace(lsOut)) == 0 {
			if fastOK && lsErr == nil {
				storeCommitHasPath(commonDir, trunkSHA, CharterRelPath, false)
			}
			// Absent on trunkRef (or root is not a git repo with trunkRef): clear any prior error.
			if tx != nil {
				if _, err := tx.Exec(`DELETE FROM meta WHERE key = ?`, CharterSyncErrorMetaKey); err != nil {
					return nil, Internalf("clearing charter sync error: %v", err)
				}
			}
			return nil, nil
		}
		if fastOK {
			storeCommitHasPath(commonDir, trunkSHA, CharterRelPath, true)
		}
	}
	showCmd := exec.CommandContext(ctx, "git", "-C", root, "show", trunkRef+":"+CharterRelPath)
	content, err := showCmd.Output()
	if err != nil {
		if tx != nil {
			if _, execErr := tx.Exec(`DELETE FROM meta WHERE key = ?`, CharterSyncErrorMetaKey); execErr != nil {
				return nil, Internalf("clearing charter sync error: %v", execErr)
			}
		}
		return nil, nil
	}
	sum := fmt.Sprintf("%x", sha256.Sum256(content))
	if r != nil {
		declared, readErr := definition.ForReader(r)
		if readErr == nil && !declared.Default && declared.SHA256 == sum {
			if tx != nil {
				if _, err := tx.Exec(`DELETE FROM meta WHERE key = ?`, CharterSyncErrorMetaKey); err != nil {
					return nil, Internalf("clearing charter sync error: %v", err)
				}
			}
			return nil, nil
		}
	}

	var applyErr error
	if tx != nil {
		_, applyErr = definition.SetTx(ctx, tx, content)
	} else {
		applyErr = validateCharterDryRun(r, content)
	}
	if applyErr != nil {
		if tx != nil {
			if _, err := tx.Exec(
				`INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
				CharterSyncErrorMetaKey, applyErr.Error(),
			); err != nil {
				return nil, Internalf("recording charter sync error: %v", err)
			}
		}
		return &SyncNote{
			File:    CharterRelPath,
			Rule:    RuleCharterSyncFailed,
			Message: applyErr.Error(),
		}, nil
	}
	if tx != nil {
		if _, err := tx.Exec(`DELETE FROM meta WHERE key = ?`, CharterSyncErrorMetaKey); err != nil {
			return nil, Internalf("clearing charter sync error: %v", err)
		}
	}
	return nil, nil
}

func validateCharterDryRun(r *store.Reader, content []byte) error {
	next, err := definition.Read(bytes.NewReader(content))
	if err != nil {
		return err
	}
	if r == nil {
		return nil
	}
	var exists int
	if err := r.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'items'`).Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		return nil
	}
	var hasKind int
	if err := r.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('items') WHERE name = 'kind'`).Scan(&hasKind); err != nil {
		return err
	}
	query := `SELECT item_id, '', state FROM items ORDER BY item_id`
	if hasKind != 0 {
		query = `SELECT item_id, COALESCE(kind, ''), state FROM items ORDER BY item_id`
	}
	rows, err := r.Query(query)
	if err != nil {
		return err
	}
	defer rows.Close()
	var occupied []string
	for rows.Next() {
		var id, kind, state string
		if err := rows.Scan(&id, &kind, &state); err != nil {
			return err
		}
		lc, ok := next.LifecycleFor(kind)
		if !ok || !lc.HasState(state) {
			if kind == "" {
				occupied = append(occupied, fmt.Sprintf("%s (%s)", id, state))
			} else {
				occupied = append(occupied, fmt.Sprintf("%s (%s: %s)", id, kind, state))
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(occupied) != 0 {
		return &definition.OccupiedStatesError{Items: occupied}
	}
	return nil
}
