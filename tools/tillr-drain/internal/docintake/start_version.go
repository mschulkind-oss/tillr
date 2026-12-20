package docintake

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash/fnv"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr/store"
)

type VersionSchema struct {
	ItemColumns   map[string]bool
	HasCriteria   bool
	HasClaimClass bool
	HasEdges      bool
	HasEdgeKind   bool
}

// ReadVersionSchema returns the current schema capabilities without probing legacy tables.
func ReadVersionSchema(r *store.Reader) (VersionSchema, error) {
	return VersionSchema{
		ItemColumns: map[string]bool{
			"allowed_paths": true,
			"seat":          true,
			"express":       true,
			"exclusive":     true,
			"workflow":      true,
			"workflow_args": true,
			"judge_mode":    true,
			"prose":         true,
			"waiting_on":    true,
		},
		HasCriteria:   true,
		HasClaimClass: true,
		HasEdges:      true,
		HasEdgeKind:   true,
	}, nil
}

type itemContent struct {
	Fields   json.RawMessage
	Conflict json.RawMessage
	Criteria []json.RawMessage
	Edges    []json.RawMessage
}

func (content *itemContent) version() (string, error) {
	raw, err := json.Marshal(content)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// ContentVersionFullScans counts how many times ReadAllItemContentVersions
// executed a full SQLite scan and JSON hash rebuild rather than serving from cache.
var ContentVersionFullScans atomic.Int64

type contentVersionsReadOnceKey struct{}

type fileStatStamp struct {
	exists  bool
	size    int64
	modNano int64
}

type storeFileStamp struct {
	db  fileStatStamp
	wal fileStatStamp
}

func statOneFile(path string) fileStatStamp {
	info, err := os.Stat(path)
	if err != nil {
		return fileStatStamp{}
	}
	return fileStatStamp{
		exists:  true,
		size:    info.Size(),
		modNano: info.ModTime().UnixNano(),
	}
}

func statStoreFiles(path string) storeFileStamp {
	return storeFileStamp{
		db:  statOneFile(path),
		wal: statOneFile(path + "-wal"),
	}
}

type contentTableStats struct {
	itemCount        int64
	maxItemUpdatedAt int64
	maxItemEventSeq  int64
	critCount        int64
	edgeCount        int64
	digest           uint64
}

type contentVersionsCacheEntry struct {
	mu          sync.Mutex
	dataVersion int64
	eventHead   int64
	anchorSeq   int64
	anchorTS    int64
	anchorKind  string
	fileStamp   storeFileStamp
	stats       contentTableStats
	hasStats    bool
	versions    map[string]string // lightweight itemID -> sha256 hex only; never retains raw JSON blobs
}

var contentVersionsCaches sync.Map // cleaned absolute store path -> *contentVersionsCacheEntry

func contentVersionsCacheFor(path string) *contentVersionsCacheEntry {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	entry, _ := contentVersionsCaches.LoadOrStore(filepath.Clean(path), &contentVersionsCacheEntry{})
	return entry.(*contentVersionsCacheEntry)
}

func readContentTableStats(r *store.Reader) (contentTableStats, bool) {
	var st contentTableStats
	err := r.QueryRow(`SELECT
		(SELECT COUNT(*) FROM items),
		(SELECT COALESCE(MAX(updated_at), 0) FROM items),
		(SELECT COALESCE(MAX(event_seq), 0) FROM items),
		(SELECT COUNT(*) FROM item_criteria),
		(SELECT COUNT(*) FROM item_edges)`).Scan(
		&st.itemCount, &st.maxItemUpdatedAt, &st.maxItemEventSeq, &st.critCount, &st.edgeCount,
	)
	if err != nil {
		return contentTableStats{}, false
	}
	h := fnv.New64a()
	writeField := func(s string) {
		var lenBuf [8]byte
		n := len(s)
		lenBuf[0] = byte(n)
		lenBuf[1] = byte(n >> 8)
		lenBuf[2] = byte(n >> 16)
		lenBuf[3] = byte(n >> 24)
		lenBuf[4] = byte(n >> 32)
		lenBuf[5] = byte(n >> 40)
		lenBuf[6] = byte(n >> 48)
		lenBuf[7] = byte(n >> 56)
		_, _ = h.Write(lenBuf[:])
		_, _ = h.Write([]byte(s))
	}
	err = readContentRows(r, `SELECT item_id, state, title, COALESCE(body_ref,''), COALESCE(design_doc,''),
		COALESCE(allowed_paths,''), COALESCE(seat,''), COALESCE(express,0), COALESCE(exclusive,0),
		COALESCE(workflow,''), COALESCE(workflow_args,''), COALESCE(judge_mode,''),
		COALESCE(prose,''), COALESCE(waiting_on,'')
		FROM items ORDER BY item_id`, nil, func(rows *sql.Rows) error {
		var id, state, title, bodyRef, designDoc, allowed, seat, wf, wfArgs, judge, prose, waiting string
		var express, exclusive int
		if err := rows.Scan(&id, &state, &title, &bodyRef, &designDoc, &allowed, &seat, &express, &exclusive, &wf, &wfArgs, &judge, &prose, &waiting); err != nil {
			return err
		}
		writeField(id)
		writeField(state)
		writeField(title)
		writeField(bodyRef)
		writeField(designDoc)
		writeField(allowed)
		writeField(seat)
		_, _ = h.Write([]byte{byte(express), byte(exclusive)})
		writeField(wf)
		writeField(wfArgs)
		writeField(judge)
		writeField(prose)
		writeField(waiting)
		return nil
	})
	if err != nil {
		return contentTableStats{}, false
	}
	_, _ = h.Write([]byte{0xff})
	err = readContentRows(r, `SELECT item_id, criterion_id, text, state, COALESCE(claim_class,'')
		FROM item_criteria ORDER BY item_id, `+itemmeta.CriterionOrderSQL("criterion_id"), nil, func(rows *sql.Rows) error {
		var id, cid, text, state, cc string
		if err := rows.Scan(&id, &cid, &text, &state, &cc); err != nil {
			return err
		}
		writeField(id)
		writeField(cid)
		writeField(text)
		writeField(state)
		writeField(cc)
		return nil
	})
	if err != nil {
		return contentTableStats{}, false
	}
	_, _ = h.Write([]byte{0xfe})
	err = readContentRows(r, `SELECT item_id, blocked_by, COALESCE(NULLIF(kind,''),'')
		FROM item_edges ORDER BY item_id, blocked_by, COALESCE(NULLIF(kind,''),'')`, nil, func(rows *sql.Rows) error {
		var id, blockedBy, kind string
		if err := rows.Scan(&id, &blockedBy, &kind); err != nil {
			return err
		}
		writeField(id)
		writeField(blockedBy)
		writeField(kind)
		return nil
	})
	if err != nil {
		return contentTableStats{}, false
	}
	st.digest = h.Sum64()
	return st, true
}

func readEventAnchor(r *store.Reader, seq int64) (int64, string, bool) {
	if seq <= 0 {
		return 0, "", true
	}
	var ts int64
	var kind string
	err := r.QueryRow(`SELECT ts, kind FROM events WHERE seq = ?`, seq).Scan(&ts, &kind)
	if err != nil {
		return 0, "", false
	}
	return ts, kind, true
}

func sameEventAnchor(r *store.Reader, seq, ts int64, kind string) bool {
	if seq <= 0 {
		return true
	}
	gotTS, gotKind, ok := readEventAnchor(r, seq)
	return ok && gotTS == ts && gotKind == kind
}

func hasItemContentDeltaEvents(r *store.Reader, sinceSeq int64) (bool, error) {
	var exists bool
	err := r.QueryRow(
		`SELECT EXISTS(SELECT 1 FROM events WHERE seq > ? AND (object_type = 'item' OR kind = ? OR kind LIKE 'item.%'))`,
		sinceSeq, item.ConflictKind,
	).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return exists, err
}

func ReadAllItemContentVersions(r *store.Reader, schema VersionSchema) (map[string]string, error) {
	if r == nil || !runhistory.IsReadOnlyReader(r) {
		return readItemContentVersions(r, schema, nil)
	}
	v, err := r.ReadOnce(contentVersionsReadOnceKey{}, func() (any, error) {
		return loadAllItemContentVersionsCached(r, schema)
	})
	if err != nil {
		return nil, err
	}
	return maps.Clone(v.(map[string]string)), nil
}

func loadAllItemContentVersionsCached(r *store.Reader, schema VersionSchema) (map[string]string, error) {
	storePath := r.StorePath()
	if storePath == "" {
		var err error
		storePath, err = runhistory.ReaderStorePath(r)
		if err != nil || storePath == "" {
			return readItemContentVersions(r, schema, nil)
		}
	}
	entry := contentVersionsCacheFor(storePath)

	dataVersion, dvErr := r.DataVersion()
	eventHead, ehErr := r.EventHeadSeq()
	fileStamp := statStoreFiles(storePath)

	entry.mu.Lock()
	cached := entry.versions
	cachedDV := entry.dataVersion
	cachedHead := entry.eventHead
	cachedAnchorSeq := entry.anchorSeq
	cachedAnchorTS := entry.anchorTS
	cachedAnchorKind := entry.anchorKind
	cachedStamp := entry.fileStamp
	cachedStats := entry.stats
	cachedHasStats := entry.hasStats
	entry.mu.Unlock()

	if cached != nil && dvErr == nil && ehErr == nil {
		// Fast path 1: store did not move at all.
		if dataVersion == cachedDV && eventHead == cachedHead && fileStamp == cachedStamp {
			return cached, nil
		}
		// Fast path 2: new events were appended; verify no item content/criteria/edges/conflict changed.
		if eventHead > cachedHead && cachedHasStats && sameEventAnchor(r, cachedAnchorSeq, cachedAnchorTS, cachedAnchorKind) {
			if stats, ok := readContentTableStats(r); ok && stats == cachedStats {
				if hasDelta, err := hasItemContentDeltaEvents(r, cachedHead); err == nil && !hasDelta {
					anchorTS, anchorKind, anchorOK := readEventAnchor(r, eventHead)
					entry.mu.Lock()
					if entry.versions != nil && eventHead >= entry.eventHead {
						entry.dataVersion = dataVersion
						entry.eventHead = eventHead
						entry.fileStamp = fileStamp
						if anchorOK {
							entry.anchorSeq = eventHead
							entry.anchorTS = anchorTS
							entry.anchorKind = anchorKind
						}
					}
					entry.mu.Unlock()
					return cached, nil
				}
			}
		}
	}

	versions, err := readItemContentVersions(r, schema, nil)
	if err != nil {
		return nil, err
	}
	if dvErr == nil && ehErr == nil {
		stats, hasStats := readContentTableStats(r)
		anchorTS, anchorKind, anchorOK := readEventAnchor(r, eventHead)
		entry.mu.Lock()
		entry.versions = versions
		entry.dataVersion = dataVersion
		entry.eventHead = eventHead
		entry.fileStamp = fileStamp
		entry.stats = stats
		entry.hasStats = hasStats
		if anchorOK {
			entry.anchorSeq = eventHead
			entry.anchorTS = anchorTS
			entry.anchorKind = anchorKind
		} else {
			entry.anchorSeq = 0
			entry.anchorTS = 0
			entry.anchorKind = ""
		}
		entry.mu.Unlock()
	}
	return versions, nil
}

func ReadItemContentVersion(r *store.Reader, schema VersionSchema, itemID string) (string, error) {
	versions, err := readItemContentVersions(r, schema, &itemID)
	if err != nil {
		return "", err
	}
	version, ok := versions[itemID]
	if !ok {
		return "", sql.ErrNoRows
	}
	return version, nil
}

// Single and bulk reads share the projection, ordering and hash. In particular,
// Place may rewrite rank, updated_at and event_seq even on neighboring rows;
// none is evidence that an already planned start's content changed.
func readItemContentVersions(r *store.Reader, _ VersionSchema, only *string) (map[string]string, error) {
	if only == nil {
		ContentVersionFullScans.Add(1)
	}
	fields := []string{"i.state", "i.title", "COALESCE(i.body_ref,'')", "COALESCE(i.design_doc,'')"}
	for _, col := range []string{"allowed_paths", "seat", "express", "exclusive", "workflow", "workflow_args", "judge_mode", "prose", "waiting_on"} {
		fallback := "''"
		if col == "express" || col == "exclusive" {
			fallback = "0"
		}
		fields = append(fields, "COALESCE(i."+col+","+fallback+")")
	}
	var where string
	var args []any
	if only != nil {
		where, args = ` WHERE i.item_id = ?`, []any{*only}
	}
	items := map[string]*itemContent{}
	// Conflicts are event-backed on trunk. Use the latest transition for the
	// item, as ReadConflicts does. Pin the object index: the kind index would
	// make SQLite search other items' conflicts for each row in a bulk read.
	itemArgs := append([]any{item.ConflictKind}, args...)
	err := readContentRows(r, `SELECT i.item_id, json_array(`+strings.Join(fields, ", ")+`),
		COALESCE((SELECT e.payload FROM events e INDEXED BY events_by_object
		WHERE e.object_id = i.item_id AND e.object_type = 'item' AND e.kind = ?
		ORDER BY e.seq DESC LIMIT 1), 'null')
		FROM items i`+where, itemArgs, func(rows *sql.Rows) error {
		var id string
		var fields, conflict []byte
		if err := rows.Scan(&id, &fields, &conflict); err != nil {
			return err
		}
		items[id] = &itemContent{Fields: fields, Conflict: conflict}
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = readContentRows(r, `SELECT i.item_id, json_array(i.criterion_id, i.text, i.state, COALESCE(i.claim_class,''))
		FROM item_criteria i`+where+` ORDER BY i.item_id, `+itemmeta.CriterionOrderSQL("i.criterion_id"), args, func(rows *sql.Rows) error {
		var id string
		var value []byte
		if err := rows.Scan(&id, &value); err != nil {
			return err
		}
		if content := items[id]; content != nil {
			content.Criteria = append(content.Criteria, value)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	edgeSelect := `json_array(i.blocked_by, COALESCE(b.state,''), COALESCE(NULLIF(i.kind,''),'` + item.EdgeKindBlockedBy + `'))`
	edgeFilter := `COALESCE(NULLIF(i.kind,''),'` + item.EdgeKindBlockedBy + `') != 'derived_from'`
	edgeWhere := ` WHERE ` + edgeFilter
	if where != "" {
		edgeWhere = where + ` AND ` + edgeFilter
	}
	err = readContentRows(r, `SELECT i.item_id, `+edgeSelect+`
		FROM item_edges i LEFT JOIN items b ON b.item_id = i.blocked_by`+edgeWhere+`
		ORDER BY i.item_id, i.blocked_by`, args, func(rows *sql.Rows) error {
		var id string
		var value []byte
		if err := rows.Scan(&id, &value); err != nil {
			return err
		}
		if content := items[id]; content != nil {
			content.Edges = append(content.Edges, value)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	versions := make(map[string]string, len(items))
	for id, content := range items {
		version, err := content.version()
		if err != nil {
			return nil, err
		}
		versions[id] = version
	}
	return versions, nil
}

func readContentRows(r *store.Reader, query string, args []any, scan func(*sql.Rows) error) error {
	rows, err := r.Query(query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}
