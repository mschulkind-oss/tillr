package workingmethods

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

// Drain event kinds emitted by workingmethods; registered in internal/storelog/events.go.
const (
	ToolingObstacleAnsweredByMethodKind = "drain.tooling-obstacle-answered-by-method"
	WorkingMethodFailedKind             = "drain.working-method-failed"
	WorkingMethodRetiredKind            = "drain.working-method-retired"
	WorkingMethodsOverBudgetKind        = "drain.working-methods-over-budget"
)

func init() {
	for _, kind := range []string{
		ToolingObstacleAnsweredByMethodKind,
		WorkingMethodFailedKind,
		WorkingMethodRetiredKind,
		WorkingMethodsOverBudgetKind,
	} {
		if err := event.Register(kind, "drain"); err != nil {
			panic(err)
		}
	}
}

// Method is one projected row from working_methods.
type Method struct {
	MethodKey     string   `json:"method_key"`
	Origin        string   `json:"origin"`
	State         string   `json:"state"`
	Summary       string   `json:"summary"`
	Commands      []string `json:"commands"`
	Paths         []string `json:"paths,omitempty"`
	Symptom       string   `json:"symptom,omitempty"`
	Recipe        string   `json:"recipe"`
	RetireWhen    string   `json:"retire_when"`
	ContentHash   string   `json:"content_hash"`
	VerifiedSHA   string   `json:"verified_sha,omitempty"`
	RetiredReason string   `json:"retired_reason,omitempty"`
	CreatedAt     int64    `json:"created_at"`
	UpdatedAt     int64    `json:"updated_at"`
}

func (m Method) Entry() item.WorkingMethodEntry {
	return item.WorkingMethodEntry{
		MethodKey:  m.MethodKey,
		Summary:    m.Summary,
		Commands:   append([]string(nil), m.Commands...),
		Paths:      append([]string(nil), m.Paths...),
		Symptom:    m.Symptom,
		Recipe:     m.Recipe,
		RetireWhen: m.RetireWhen,
	}
}

func isMissingTable(err error) bool {
	return err != nil && strings.Contains(err.Error(), "no such table")
}

// ListMethods reads working_methods rows ordered by method_key, optionally filtered by state.
func ListMethods(r *store.Reader, stateFilter string) ([]Method, error) {
	query := `SELECT method_key, origin, state, summary, commands_json, paths_json, symptom, recipe, retire_when, content_hash, verified_sha, retired_reason, created_at, updated_at FROM working_methods`
	var args []any
	if stateFilter != "" {
		query += ` WHERE state = ?`
		args = append(args, stateFilter)
	}
	query += ` ORDER BY method_key ASC`
	rows, err := r.Query(query, args...)
	if err != nil {
		if isMissingTable(err) {
			return nil, nil
		}
		return nil, err
	}
	defer rows.Close()
	var out []Method
	for rows.Next() {
		var m Method
		var cmdJSON, pathJSON string
		if err := rows.Scan(&m.MethodKey, &m.Origin, &m.State, &m.Summary, &cmdJSON, &pathJSON, &m.Symptom, &m.Recipe, &m.RetireWhen, &m.ContentHash, &m.VerifiedSHA, &m.RetiredReason, &m.CreatedAt, &m.UpdatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(cmdJSON), &m.Commands)
		_ = json.Unmarshal([]byte(pathJSON), &m.Paths)
		out = append(out, m)
	}
	return out, rows.Err()
}

// LoadActiveMethods reads all active working_methods rows ordered by method_key.
func LoadActiveMethods(r *store.Reader) ([]Method, error) {
	return ListMethods(r, item.WorkingMethodStateActive)
}

// PinnedKeysForItem returns method_keys delivered via 'obstacle-answer' for any prior run of itemID.
func PinnedKeysForItem(r *store.Reader, itemID string) (map[string]bool, error) {
	out := map[string]bool{}
	if itemID == "" {
		return out, nil
	}
	rows, err := r.Query(`SELECT DISTINCT method_key FROM working_method_deliveries WHERE item_id = ? AND delivery_kind = 'obstacle-answer'`, itemID)
	if err != nil {
		if isMissingTable(err) {
			return out, nil
		}
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		out[key] = true
	}
	return out, rows.Err()
}

// LoadMethodReportSources returns the set of source_item_id values recorded in working_method_reports per method_key.
func LoadMethodReportSources(r *store.Reader) (map[string]map[string]bool, error) {
	out := map[string]map[string]bool{}
	rows, err := r.Query(`SELECT DISTINCT method_key, source_item_id FROM working_method_reports`)
	if err != nil {
		if isMissingTable(err) {
			return out, nil
		}
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var key, src string
		if err := rows.Scan(&key, &src); err != nil {
			return nil, err
		}
		if out[key] == nil {
			out[key] = map[string]bool{}
		}
		out[key][src] = true
	}
	return out, rows.Err()
}

// LoadContestedMethodKeys returns the set of active tracked method_keys whose current
// content_hash has at least one recorded failure in working_method_failures (OQ-WM3 Option A).
func LoadContestedMethodKeys(r *store.Reader) (map[string]bool, error) {
	out := map[string]bool{}
	rows, err := r.Query(`SELECT DISTINCT wm.method_key FROM working_methods wm JOIN working_method_failures wmf ON wmf.method_key = wm.method_key AND wmf.content_hash = wm.content_hash WHERE wm.origin = ? AND wm.state = ?`,
		item.WorkingMethodOriginTracked, item.WorkingMethodStateActive)
	if err != nil {
		if isMissingTable(err) {
			return out, nil
		}
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		out[key] = true
	}
	return out, rows.Err()
}

// LoadSiblingItemIDs finds items sharing design_doc, companion plan stem, item_splits lineage, or item_followups.source_item_id with itemID.
func LoadSiblingItemIDs(r *store.Reader, itemID string) (map[string]bool, error) {
	out := map[string]bool{}
	if itemID == "" {
		return out, nil
	}
	out[itemID] = true
	var designDoc, bodyRef string
	err := r.QueryRow(`SELECT COALESCE(design_doc,''), COALESCE(body_ref,'') FROM items WHERE item_id = ?`, itemID).Scan(&designDoc, &bodyRef)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if designDoc != "" {
		rows, err := r.Query(`SELECT item_id FROM items WHERE design_doc = ?`, designDoc)
		if err == nil {
			for rows.Next() {
				var id string
				if rows.Scan(&id) == nil {
					out[id] = true
				}
			}
			rows.Close()
		}
	}
	if stem := planStemFromRef(bodyRef); stem != "" {
		rows, err := r.Query(`SELECT item_id, COALESCE(body_ref,'') FROM items WHERE body_ref <> ''`)
		if err == nil {
			for rows.Next() {
				var id, ref string
				if rows.Scan(&id, &ref) == nil && planStemFromRef(ref) == stem {
					out[id] = true
				}
			}
			rows.Close()
		}
	}
	// item_splits lineage (parent/children)
	if rows, err := r.Query(`SELECT parent_id, child_id FROM item_splits WHERE parent_id = ? OR child_id = ?`, itemID, itemID); err == nil {
		for rows.Next() {
			var p, c string
			if rows.Scan(&p, &c) == nil {
				out[p] = true
				out[c] = true
			}
		}
		rows.Close()
	}
	// item_followups lineage
	if rows, err := r.Query(`SELECT source_item_id, COALESCE(target_item_id,'') FROM item_followups WHERE source_item_id = ? OR target_item_id = ?`, itemID, itemID); err == nil {
		for rows.Next() {
			var s, t string
			if rows.Scan(&s, &t) == nil {
				if s != "" {
					out[s] = true
				}
				if t != "" {
					out[t] = true
				}
			}
		}
		rows.Close()
	}
	return out, nil
}

func planStemFromRef(ref string) string {
	pathOnly := strings.SplitN(ref, "#", 2)[0]
	if pathOnly == "" {
		return ""
	}
	return filepath.ToSlash(filepath.Clean(pathOnly))
}

// RecordMethod validates and records a working method either into the tracked Markdown file
// (when tracked is true) or into the store as an active run-staged method.
func RecordMethod(ctx context.Context, root, dbPath string, entry item.WorkingMethodEntry, tracked bool, at time.Time) (Method, error) {
	if err := item.ValidateEntry(entry); err != nil {
		return Method{}, err
	}
	entry = item.NormalizeEntry(entry)
	hash := item.EntryHash(entry)
	now := at.UTC().UnixMilli()
	if tracked {
		file, err := trackedFilePath(root)
		if err != nil {
			return Method{}, err
		}
		if err := upsertTrackedFile(file, entry); err != nil {
			return Method{}, err
		}
		if dbPath != "" {
			s, err := store.Open(ctx, dbPath, true)
			if err != nil {
				return Method{}, err
			}
			defer s.Close()
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				return upsertMethodRow(tx, entry, item.WorkingMethodOriginTracked, item.WorkingMethodStateActive, hash, "", now)
			}); err != nil {
				return Method{}, err
			}
		}
		return methodFromEntry(entry, item.WorkingMethodOriginTracked, item.WorkingMethodStateActive, hash, now), nil
	}
	if dbPath == "" {
		return Method{}, fmt.Errorf("store path is required to record a run-staged working method")
	}
	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		return Method{}, err
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return upsertMethodRow(tx, entry, item.WorkingMethodOriginRunStaged, item.WorkingMethodStateActive, hash, "", now)
	}); err != nil {
		return Method{}, err
	}
	return methodFromEntry(entry, item.WorkingMethodOriginRunStaged, item.WorkingMethodStateActive, hash, now), nil
}

// PromoteMethod writes a run-staged working method into the configured tracked Markdown file
// (stripping all run/item provenance) and updates its store origin to tracked/active.
func PromoteMethod(ctx context.Context, root, dbPath, methodKey string, at time.Time) (string, error) {
	if dbPath == "" || root == "" {
		return "", fmt.Errorf("both --root and --store are required to promote a working method")
	}
	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		return "", err
	}
	defer s.Close()
	var m Method
	var found bool
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		list, err := ListMethods(r, "")
		if err != nil {
			return err
		}
		for _, item := range list {
			if item.MethodKey == methodKey {
				m = item
				found = true
				break
			}
		}
		return nil
	}); err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("working method %q not found in store", methodKey)
	}
	entry := item.NormalizeEntry(m.Entry())
	if err := item.ValidateEntry(entry); err != nil {
		return "", err
	}
	file, err := trackedFilePath(root)
	if err != nil {
		return "", err
	}
	if err := upsertTrackedFile(file, entry); err != nil {
		return "", err
	}
	hash := item.EntryHash(entry)
	now := at.UTC().UnixMilli()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return upsertMethodRow(tx, entry, item.WorkingMethodOriginTracked, item.WorkingMethodStateActive, hash, m.VerifiedSHA, now)
	}); err != nil {
		return "", err
	}
	return file, nil
}

// RetireMethod transitions a working method to retired in the store, emits
// drain.working-method-retired, and optionally removes its section from the tracked file.
func RetireMethod(ctx context.Context, root, dbPath, methodKey, by, reason string, writeTracked bool, at time.Time) error {
	if methodKey == "" {
		return fmt.Errorf("method_key is required")
	}
	if reason == "" {
		if by != "" {
			reason = "retired-by:" + by
		} else {
			reason = "retired-by-operator"
		}
	}
	if writeTracked {
		if root == "" {
			return fmt.Errorf("--root is required with --write-tracked")
		}
		file, err := trackedFilePath(root)
		if err != nil {
			return err
		}
		if err := removeTrackedFileEntry(file, methodKey); err != nil {
			return err
		}
	}
	if dbPath == "" {
		return nil
	}
	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		return err
	}
	defer s.Close()
	now := at.UTC()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		res, err := tx.Exec(`UPDATE working_methods SET state = ?, retired_reason = ?, updated_at = ? WHERE method_key = ? AND state <> ?`,
			item.WorkingMethodStateRetired, reason, now.UnixMilli(), methodKey, item.WorkingMethodStateRetired)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			var state string
			err := tx.QueryRow(`SELECT state FROM working_methods WHERE method_key = ?`, methodKey).Scan(&state)
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("working method %q not found", methodKey)
			}
			if err != nil {
				return err
			}
			return nil
		}
		payload, _ := json.Marshal(map[string]any{
			"method_key": methodKey,
			"by":         by,
			"reason":     reason,
		})
		_, err = tx.Append(event.Event{
			Kind:       WorkingMethodRetiredKind,
			ObjectType: "working-method",
			ObjectID:   &methodKey,
			Payload:    payload,
			At:         now,
		})
		return err
	})
}

func trackedFilePath(root string) (string, error) {
	if root == "" {
		return "", fmt.Errorf("--root is required for tracked working-methods file operations")
	}
	cfg, err := settings.Read(root)
	if err != nil {
		return "", err
	}
	rel := cfg.WorkingMethods.File
	if rel == "" {
		rel = settings.DefaultWorkingMethodsFile
	}
	return filepath.Join(root, filepath.FromSlash(rel)), nil
}

func upsertTrackedFile(file string, entry item.WorkingMethodEntry) error {
	var entries []item.WorkingMethodEntry
	raw, err := os.ReadFile(file)
	if err == nil {
		parsed, problems := item.ParseWorkingMethods(raw)
		if len(problems) > 0 {
			return fmt.Errorf("%s:%d: %s", file, problems[0].Line, problems[0].Message)
		}
		entries = parsed
	} else if !os.IsNotExist(err) {
		return err
	}
	replaced := false
	for i := range entries {
		if entries[i].MethodKey == entry.MethodKey {
			entries[i] = entry
			replaced = true
			break
		}
	}
	if !replaced {
		entries = append(entries, entry)
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].MethodKey < entries[j].MethodKey })
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	return os.WriteFile(file, []byte(item.RenderWorkingMethods(entries)), 0o644)
}

func removeTrackedFileEntry(file, methodKey string) error {
	raw, err := os.ReadFile(file)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	entries, problems := item.ParseWorkingMethods(raw)
	if len(problems) > 0 {
		return fmt.Errorf("%s:%d: %s", file, problems[0].Line, problems[0].Message)
	}
	kept := make([]item.WorkingMethodEntry, 0, len(entries))
	for _, e := range entries {
		if e.MethodKey != methodKey {
			kept = append(kept, e)
		}
	}
	return os.WriteFile(file, []byte(item.RenderWorkingMethods(kept)), 0o644)
}

func upsertMethodRow(tx *store.Tx, e item.WorkingMethodEntry, origin, state, hash, verifiedSHA string, now int64) error {
	cmds, _ := json.Marshal(nonNilStrings(e.Commands))
	paths, _ := json.Marshal(nonNilStrings(e.Paths))
	var existing string
	err := tx.QueryRow(`SELECT method_key FROM working_methods WHERE method_key = ?`, e.MethodKey).Scan(&existing)
	if errors.Is(err, sql.ErrNoRows) {
		_, err = tx.Exec(`INSERT INTO working_methods (method_key, origin, state, summary, commands_json, paths_json, symptom, recipe, retire_when, content_hash, verified_sha, retired_reason, created_at, updated_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			e.MethodKey, origin, state, e.Summary, string(cmds), string(paths), e.Symptom, e.Recipe, e.RetireWhen, hash, verifiedSHA, "", now, now)
		return err
	}
	if err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE working_methods SET origin = ?, state = ?, summary = ?, commands_json = ?, paths_json = ?, symptom = ?, recipe = ?, retire_when = ?, content_hash = ?, verified_sha = COALESCE(NULLIF(?, ''), verified_sha), retired_reason = '', updated_at = ? WHERE method_key = ?`,
		origin, state, e.Summary, string(cmds), string(paths), e.Symptom, e.Recipe, e.RetireWhen, hash, verifiedSHA, now, e.MethodKey)
	return err
}

func methodFromEntry(e item.WorkingMethodEntry, origin, state, hash string, now int64) Method {
	return Method{
		MethodKey:   e.MethodKey,
		Origin:      origin,
		State:       state,
		Summary:     e.Summary,
		Commands:    append([]string(nil), e.Commands...),
		Paths:       append([]string(nil), e.Paths...),
		Symptom:     e.Symptom,
		Recipe:      e.Recipe,
		RetireWhen:  e.RetireWhen,
		ContentHash: hash,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
}

func nonNilStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	return in
}
