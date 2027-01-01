package bench

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

type closedLoopSnapshot struct {
	CapturedAt  time.Time `json:"captured_at"`
	InputDigest string    `json:"input_digest"`
	Omissions   []string  `json:"omissions"`
	closedLoopSnapshotInput
}

type closedLoopSnapshotInput struct {
	SchemaVersion int                         `json:"schema_version"`
	RepoHead      string                      `json:"repo_head"`
	Item          map[string]any              `json:"item"`
	Brief         string                      `json:"brief"`
	BodySource    string                      `json:"body_source,omitempty"`
	Criteria      []map[string]any            `json:"criteria"`
	Amendments    []map[string]any            `json:"amendments"`
	Events        []closedLoopSnapshotEvent   `json:"events"`
	Attempts      []closedLoopSnapshotAttempt `json:"attempt_ledger"`
}

type closedLoopSnapshotEvent struct {
	Seq        int64           `json:"seq"`
	TS         int64           `json:"ts"`
	Kind       string          `json:"kind"`
	ObjectType *string         `json:"object_type"`
	ObjectID   *string         `json:"object_id"`
	Revision   *int64          `json:"revision"`
	Payload    json.RawMessage `json:"payload"`
}

type closedLoopSnapshotAttempt struct {
	RunID        string                `json:"run_id"`
	State        string                `json:"state,omitempty"`
	StartedAt    int64                 `json:"started_at,omitempty"`
	BaseSHA      string                `json:"base_sha,omitempty"`
	CandidateSHA string                `json:"candidate_sha,omitempty"`
	ArtifactRefs []snapshotArtifactRef `json:"artifact_refs"`
}

type snapshotArtifactRef struct {
	Kind string `json:"kind"`
	Ref  string `json:"ref"`
}

func openClosedLoopSnapshotDB(path string) (*sql.DB, error) {
	uri := url.URL{Scheme: "file", OmitHost: true, Path: filepath.ToSlash(path), RawQuery: "mode=ro&readonly_shm=1&_pragma=busy_timeout(5000)"}
	return sql.Open("sqlite", uri.String())
}

// CaptureClosedLoopSnapshot records the committed store slice in a new directory.
// The digest identifies serialized inputs, not capture time or local artifact availability.
func CaptureClosedLoopSnapshot(ctx context.Context, root, itemID, out string) error {
	if strings.TrimSpace(itemID) == "" || strings.TrimSpace(out) == "" {
		return errors.New("snapshot requires an item ID and output directory")
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	db, err := openClosedLoopSnapshotDB(filepath.Join(root, ".tillr", "state.db"))
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return fmt.Errorf("open state database: %w", err)
	}
	defer tx.Rollback()
	s := closedLoopSnapshot{CapturedAt: time.Now().UTC(), Omissions: []string{}, closedLoopSnapshotInput: closedLoopSnapshotInput{SchemaVersion: 1}}
	if err := s.readStore(ctx, tx, itemID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	rawHead, err := git(ctx, root, nil, nil, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	s.RepoHead = strings.TrimSpace(string(rawHead))
	ref, _ := s.Item["body_ref"].(string)
	if file, _, _ := strings.Cut(ref, "#"); file != "" {
		raw, err := git(ctx, root, nil, nil, "show", s.RepoHead+":"+file)
		if err != nil {
			s.Omissions = append(s.Omissions, "brief body source unavailable at repo HEAD: "+ref)
		} else {
			s.BodySource = string(raw)
		}
	}
	if strings.TrimSpace(s.Brief) == "" && s.BodySource == "" {
		s.Omissions = append(s.Omissions, "item brief unavailable")
	}
	s.noteArtifactOmissions(root)
	input, err := json.Marshal(s.closedLoopSnapshotInput)
	if err != nil {
		return err
	}
	s.InputDigest = fmt.Sprintf("%x", sha256.Sum256(input))
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	// Refuse existing output so capture cannot overwrite earlier evidence or the store.
	if err := os.Mkdir(out, 0700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(out, "snapshot.json"), append(raw, '\n'), 0600); err != nil {
		_ = os.Remove(out)
		return err
	}
	if err := writeSnapshotEventLog(filepath.Join(out, "events.jsonl"), s.Events); err != nil {
		_ = os.Remove(filepath.Join(out, "events.jsonl"))
		_ = os.Remove(filepath.Join(out, "snapshot.json"))
		_ = os.Remove(out)
		return err
	}
	return nil
}

func (s *closedLoopSnapshot) readStore(ctx context.Context, tx *sql.Tx, itemID string) error {
	items, err := snapshotRows(ctx, tx, `SELECT * FROM items WHERE item_id = ?`, itemID)
	if err != nil {
		return err
	}
	if len(items) == 0 {
		return fmt.Errorf("item %q not found", itemID)
	}
	s.Item = items[0]
	s.Brief, _ = s.Item["task"].(string)
	s.Criteria, err = snapshotRows(ctx, tx, `SELECT * FROM item_criteria WHERE item_id = ? ORDER BY criterion_id`, itemID)
	if err != nil {
		return err
	}
	var hasAmendments bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='request_amendments')`).Scan(&hasAmendments); err != nil {
		return err
	}
	s.Amendments = []map[string]any{}
	if hasAmendments {
		s.Amendments, err = snapshotRows(ctx, tx, `SELECT * FROM request_amendments WHERE item_id = ? ORDER BY seq`, itemID)
		if err != nil {
			return err
		}
	} else {
		s.Omissions = append(s.Omissions, "amendment history unavailable: request_amendments table absent")
	}
	s.Events, err = snapshotEvents(ctx, tx, itemID)
	if err != nil {
		return err
	}
	hasItemEvent := slices.ContainsFunc(s.Events, func(e closedLoopSnapshotEvent) bool {
		return e.ObjectType != nil && *e.ObjectType == "item" && e.ObjectID != nil && *e.ObjectID == itemID
	})
	if !hasItemEvent {
		s.Omissions = append(s.Omissions, "item event history unavailable")
	}
	runs, err := snapshotRows(ctx, tx, `SELECT run_id, state, started_at, artifact_refs FROM runs WHERE item_id = ? ORDER BY started_at, run_id`, itemID)
	if err != nil {
		return err
	}
	return s.recordAttempts(runs)
}

func snapshotRows(ctx context.Context, tx *sql.Tx, query, itemID string) ([]map[string]any, error) {
	rows, err := tx.QueryContext(ctx, query, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	vals, dest := make([]any, len(cols)), make([]any, len(cols))
	for i := range vals {
		dest[i] = &vals[i]
	}
	result := []map[string]any{}
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		row := make(map[string]any, len(cols))
		for i, col := range cols {
			row[col] = vals[i]
		}
		result = append(result, row)
	}
	return result, rows.Err()
}

func snapshotEvents(ctx context.Context, tx *sql.Tx, itemID string) ([]closedLoopSnapshotEvent, error) {
	// Follow both the run projection and explicit event links (which can predate or
	// outlive the projection). Decisions use the item-scoped decision envelope.
	rows, err := tx.QueryContext(ctx, `WITH linked_runs(id) AS (
  SELECT run_id FROM runs WHERE item_id = ?1
  UNION SELECT object_id FROM events WHERE object_type='run' AND (json_extract(payload,'$.item_id') = ?1 OR json_extract(payload,'$.decision.item_id') = ?1)
  UNION SELECT json_extract(payload,'$.run_id') FROM events WHERE json_extract(payload,'$.item_id') = ?1
 ) SELECT seq, ts, kind, object_type, object_id, revision, payload FROM events
 WHERE (object_type='item' AND object_id = ?1)
    OR json_extract(payload,'$.item_id') = ?1
    OR (object_type='run' AND object_id IN (SELECT id FROM linked_runs))
    OR json_extract(payload,'$.run_id') IN (SELECT id FROM linked_runs)
    OR (object_type='decision' AND json_extract(payload,'$.scope.kind')='items'
        AND instr(',' || replace(json_extract(payload,'$.scope.ref'), ' ', '') || ',', ',' || ?1 || ',') > 0)
 ORDER BY seq`, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := []closedLoopSnapshotEvent{}
	for rows.Next() {
		var e closedLoopSnapshotEvent
		var payload string
		if err := rows.Scan(&e.Seq, &e.TS, &e.Kind, &e.ObjectType, &e.ObjectID, &e.Revision, &payload); err != nil {
			return nil, err
		}
		e.Payload = json.RawMessage(payload)
		events = append(events, e)
	}
	return events, rows.Err()
}

func (s *closedLoopSnapshot) recordAttempts(runs []map[string]any) error {
	s.Attempts = []closedLoopSnapshotAttempt{}
	indices := map[string]int{}
	for _, row := range runs {
		runID, _ := row["run_id"].(string)
		state, _ := row["state"].(string)
		started, _ := row["started_at"].(int64)
		refs, _ := row["artifact_refs"].(string)
		attempt := closedLoopSnapshotAttempt{RunID: runID, State: state, StartedAt: started}
		if err := json.Unmarshal([]byte(refs), &attempt.ArtifactRefs); err != nil {
			return fmt.Errorf("run %s: artifact_refs: %w", runID, err)
		}
		indices[runID] = len(s.Attempts)
		s.Attempts = append(s.Attempts, attempt)
	}
	for _, event := range s.Events {
		var evidence struct {
			RunID        string `json:"run_id"`
			BaseSHA      string `json:"base_sha"`
			HeadSHA      string `json:"head_sha"`
			CandidateSHA string `json:"candidate_sha"`
		}
		if err := json.Unmarshal(event.Payload, &evidence); err != nil {
			return fmt.Errorf("event %d: %w", event.Seq, err)
		}
		if event.ObjectType != nil && *event.ObjectType == "run" && event.ObjectID != nil {
			evidence.RunID = *event.ObjectID
		}
		if evidence.RunID == "" {
			continue
		}
		i, exists := indices[evidence.RunID]
		if !exists {
			i = len(s.Attempts)
			indices[evidence.RunID] = i
			s.Attempts = append(s.Attempts, closedLoopSnapshotAttempt{RunID: evidence.RunID, StartedAt: event.TS})
			s.Omissions = append(s.Omissions, evidence.RunID+": run metadata unavailable")
		}
		a := &s.Attempts[i]
		// Only update the pair from one event; never combine a SHA with a
		// different event's comparison base.
		candidate := evidence.CandidateSHA
		if candidate == "" {
			candidate = evidence.HeadSHA
		}
		if evidence.BaseSHA != "" || candidate != "" {
			if a.BaseSHA == "" || a.CandidateSHA == "" || evidence.BaseSHA != "" && candidate != "" {
				a.BaseSHA, a.CandidateSHA = evidence.BaseSHA, candidate
			}
		}
	}
	slices.SortFunc(s.Attempts, func(a, b closedLoopSnapshotAttempt) int {
		if a.StartedAt < b.StartedAt {
			return -1
		}
		if a.StartedAt > b.StartedAt {
			return 1
		}
		return strings.Compare(a.RunID, b.RunID)
	})
	return nil
}

func (s *closedLoopSnapshot) noteArtifactOmissions(root string) {
	for _, a := range s.Attempts {
		if a.BaseSHA == "" {
			s.Omissions = append(s.Omissions, a.RunID+": base SHA unavailable")
		}
		if a.CandidateSHA == "" {
			s.Omissions = append(s.Omissions, a.RunID+": candidate SHA unavailable")
		}
		if len(a.ArtifactRefs) == 0 {
			s.Omissions = append(s.Omissions, a.RunID+": no historical artifact references")
		}
		for _, ref := range a.ArtifactRefs {
			path := ref.Ref
			if !filepath.IsAbs(path) {
				path = filepath.Join(root, path)
			}
			if _, err := os.Stat(path); ref.Ref == "" || err != nil {
				s.Omissions = append(s.Omissions, fmt.Sprintf("%s: %s artifact unavailable: %s", a.RunID, ref.Kind, ref.Ref))
			}
		}
	}
}

func writeSnapshotEventLog(path string, events []closedLoopSnapshotEvent) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(f)
	for _, event := range events {
		if err := encoder.Encode(event); err != nil {
			return errors.Join(err, f.Close())
		}
	}
	return f.Close()
}
