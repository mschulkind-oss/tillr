package desk

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

const CommentRepliesFile = "replies.jsonl"

func ItemIsComment(id string) bool  { return item.IsCommentItem(id) }
func CommentDesk(doc string) string { return "desk-" + item.CommentDocumentName(doc) }

func CleanDeskMarkdownPath(p string) (string, bool) {
	if p == "" {
		return "", false
	}
	doc := filepath.ToSlash(filepath.Clean(p))
	if filepath.IsAbs(doc) || doc == ".." || strings.HasPrefix(doc, "../") || strings.ContainsAny(doc, "*?[") || filepath.Ext(doc) != ".md" {
		return "", false
	}
	return doc, true
}

func ReadDeskOwners(r *store.Reader, held map[string]bool) (map[string]string, error) {
	owners := map[string]string{}
	for lane, busy := range held {
		if !busy || !strings.HasPrefix(lane, "desk-") {
			continue
		}
		var raw []byte
		err := r.QueryRow("SELECT payload FROM events WHERE kind=? AND object_type='lane' AND object_id=? ORDER BY seq DESC LIMIT 1", run.AllocateKind, lane).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var allocation struct {
			ItemID string `json:"item_id"`
		}
		if err := json.Unmarshal(raw, &allocation); err != nil {
			return nil, err
		}
		owners[lane] = allocation.ItemID
	}
	return owners, nil
}

func DocumentDesk(lane string) bool {
	return strings.HasPrefix(lane, "desk-") && lane != "desk-trunk-fixer"
}

type LastDesigner struct {
	Document             string `json:"document"`
	SessionID            string `json:"session_id"`
	Backend              string `json:"backend"`
	Model                string `json:"model"`
	Desk                 string `json:"desk"`
	RunID                string `json:"run_id"`
	LastRequest          string `json:"last_request"`
	CacheLifetimeSeconds *int   `json:"cache_lifetime_seconds"`
	ContextTokens        *int   `json:"context_tokens"`
	BlobID               string `json:"blob_id"`
	Compacted            bool   `json:"compacted"`
	Transcript           string `json:"transcript"`
}

type CommentReply struct {
	Path            string `json:"path,omitempty"`
	ID              string `json:"id"`
	Round           int    `json:"round"`
	Summary         string `json:"summary"`
	Nonce           string `json:"nonce,omitempty"`
	RootTextVersion string `json:"root_text_version,omitempty"`
}

func ReadDesigner(r *store.Reader, doc string) (*LastDesigner, error) {
	var exists bool
	if err := r.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='last_designers')").Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, nil
	}
	var raw string
	err := r.QueryRow("SELECT record FROM last_designers WHERE document=?", doc).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var d LastDesigner
	if err = json.Unmarshal([]byte(raw), &d); err != nil {
		return nil, err
	}
	return &d, nil
}

// DesignerSep joins the parts of a keyed last_designers row. last_designers keeps one
// row per document (the latest designer, which every older reader sees) and one row
// per (document, backend, route) so a fallback profile's designer turn never
// overwrites the preferred profile's saved session.
const DesignerSep = "\x1f"

func DesignerKey(doc, backend, route string) string {
	return doc + DesignerSep + backend + DesignerSep + route
}

// ReadDesignerFor answers the saved designer for exactly this document, backend and
// route, or nil. It does not fall back to the document's latest row.
func ReadDesignerFor(r *store.Reader, doc, backend, route string) (*LastDesigner, error) {
	return ReadDesigner(r, DesignerKey(doc, backend, route))
}

// ReadDesignersFor answers every keyed designer saved for the document.
func ReadDesignersFor(r *store.Reader, doc string) ([]*LastDesigner, error) {
	var exists bool
	if err := r.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='last_designers')").Scan(&exists); err != nil || !exists {
		return nil, err
	}
	rows, err := r.Query("SELECT record FROM last_designers WHERE substr(document,1,?)=? ORDER BY document", len(doc+DesignerSep), doc+DesignerSep)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*LastDesigner
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var d LastDesigner
		if err := json.Unmarshal([]byte(raw), &d); err != nil {
			return nil, err
		}
		out = append(out, &d)
	}
	return out, rows.Err()
}
