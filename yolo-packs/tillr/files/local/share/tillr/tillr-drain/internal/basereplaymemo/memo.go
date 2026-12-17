package basereplaymemo

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"os/exec"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// CheckDir is the tracked check registry whose blobs define registry_digest.
const CheckDir = "tools/gate/checks"

// RegistryDigest is the digest of the check registry at baseSHA: SHA-256 over the
// sorted tree listing (blob ids included) of CheckDir. It returns "" when the
// digest cannot be resolved; callers fail closed and never memoize under an empty digest.
func RegistryDigest(ctx context.Context, root, baseSHA string) string {
	if root == "" || baseSHA == "" {
		return ""
	}
	out, err := exec.CommandContext(ctx, "git", "-C", root, "ls-tree", "-r", baseSHA, "--", CheckDir).Output()
	if err != nil || len(out) == 0 {
		return ""
	}
	sum := sha256.Sum256(out)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// Row is one persisted definite verdict for a single check.
type Row struct {
	Verdict    string
	LogPath    string
	RecordedAt time.Time
}

// Lookup reads the memo row for one key. ok is false when no row exists.
func Lookup(ctx context.Context, storePath, baseSHA, checkID, digest, scope string) (row Row, ok bool, err error) {
	s, err := store.Open(ctx, storePath, false)
	if err != nil {
		return row, false, err
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var recorded string
		scanErr := r.QueryRow(`SELECT verdict, log_path, recorded_at FROM base_replay_verdicts
			WHERE base_sha = ? AND check_id = ? AND registry_digest = ? AND target_scope = ?`,
			baseSHA, checkID, digest, scope).Scan(&row.Verdict, &row.LogPath, &recorded)
		if errors.Is(scanErr, sql.ErrNoRows) {
			return nil
		}
		if scanErr != nil {
			return scanErr
		}
		row.RecordedAt, _ = time.Parse(time.RFC3339Nano, recorded)
		ok = true
		return nil
	})
	return row, ok, err
}

// Persist records one definite verdict (green or red) for a single check.
// Callers only persist Known==true outcomes.
func Persist(ctx context.Context, storePath, baseSHA, checkID, digest, scope, verdict, logPath, runID string) error {
	s, err := store.Open(ctx, storePath, false)
	if err != nil {
		return err
	}
	writeErr := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT OR REPLACE INTO base_replay_verdicts
			(base_sha, check_id, registry_digest, target_scope, verdict, log_path, run_id, recorded_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			baseSHA, checkID, digest, scope, verdict, logPath, runID, time.Now().UTC().Format(time.RFC3339Nano))
		return err
	})
	return errors.Join(writeErr, s.Close())
}

// Delete drops the memo row for one key, so the check runs again on the next replay.
func Delete(ctx context.Context, storePath, baseSHA, checkID, digest, scope string) error {
	s, err := store.Open(ctx, storePath, false)
	if err != nil {
		return err
	}
	writeErr := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`DELETE FROM base_replay_verdicts
			WHERE base_sha = ? AND check_id = ? AND registry_digest = ? AND target_scope = ?`,
			baseSHA, checkID, digest, scope)
		return err
	})
	return errors.Join(writeErr, s.Close())
}
