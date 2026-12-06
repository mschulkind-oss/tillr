package watch

import (
	"context"
	"database/sql"
	"encoding/json"
	"sync"
	"time"
)

// StateEvent is one watch notice event in a state backend's log. Every backend
// numbers its notice events with one increasing sequence, which delivery
// cursors index.
type StateEvent struct {
	Seq        int64
	Kind       string
	ObjectType string
	ObjectID   string
	Payload    json.RawMessage
	At         time.Time
}

// StateTables names the backend's tables whose names differ between backends,
// so one query can be written against either: the notice event log and the
// per-owner delivery cursors. Both tables have the same columns in every
// backend.
type StateTables struct {
	Events   string
	Delivery string
}

// StateReader is a read snapshot of watch state.
type StateReader interface {
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
	// NoticesSince answers the notice events with seq greater than since, in
	// seq order, limited to kinds when any are named.
	NoticesSince(since int64, kinds ...string) ([]StateEvent, error)
}

// StateWriter is one short write transaction over watch state: the rows it
// changes and the notice events it appends commit together or not at all.
type StateWriter interface {
	StateReader
	Exec(query string, args ...any) (sql.Result, error)
	// AppendNotice appends one notice event and answers its sequence.
	AppendNotice(e StateEvent) (int64, error)
}

// WatchState is where the watcher keeps episodes, cursors, overrides and
// notices. Evaluation reads a snapshot first and then applies its changes in
// one short write transaction, so a writer never holds the lock while it
// plans.
type WatchState interface {
	ReadState(ctx context.Context, fn func(StateReader) error) error
	WriteState(ctx context.Context, fn func(StateWriter) error) error
	Tables() StateTables
	// ItemRefsMustExist reports whether an `--item` reference must name an
	// existing item. The tillr store checks its items table; a standalone
	// state file accepts any non-empty external reference.
	ItemRefsMustExist() bool
	Close() error
}

// StateQuerier is the read surface the watch-state helpers need. A tillr
// store reader, a store transaction and either backend's StateReader all
// satisfy it.
type StateQuerier interface {
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}

// stateTabler is implemented by a backend transaction whose notice and
// delivery tables are not the tillr store's.
type stateTabler interface {
	stateTables() StateTables
}

// storeTables names the tillr store's notice log and delivery cursors.
var storeTables = StateTables{Events: "events", Delivery: "foreground_delivery"}

// noticeTables names the notice log and delivery cursor tables q reads: the
// tillr store's unless q is a backend transaction that names its own.
func noticeTables(q StateQuerier) StateTables {
	if u, ok := q.(interface{ unwrap() StateQuerier }); ok {
		q = u.unwrap()
	}
	if t, ok := q.(stateTabler); ok {
		return t.stateTables()
	}
	return storeTables
}

// stateHeadSeq answers the newest observation sequence the state has seen:
// the tillr store's event head, or for a standalone state file the newest
// recorded source cursor.
func stateHeadSeq(q StateQuerier) (int64, error) {
	if u, ok := q.(interface{ unwrap() StateQuerier }); ok {
		q = u.unwrap()
	}
	if h, ok := q.(interface{ EventHeadSeq() (int64, error) }); ok {
		return h.EventHeadSeq()
	}
	var head int64
	err := q.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM source_cursors`).Scan(&head)
	return head, err
}

// readOnce memoizes load per key when q offers a per-snapshot memo, and runs
// it directly otherwise.
func readOnce(q StateQuerier, key any, load func() (any, error)) (any, error) {
	if ro, ok := q.(interface {
		ReadOnce(key any, load func() (any, error)) (any, error)
	}); ok {
		return ro.ReadOnce(key, load)
	}
	return load()
}

type schemaColKey struct {
	table string
	col   string
}

type schemaCache struct {
	mu     sync.Mutex
	tables map[string]bool
	cols   map[schemaColKey]bool
}

func newSchemaCache() *schemaCache {
	return &schemaCache{
		tables: map[string]bool{},
		cols:   map[schemaColKey]bool{},
	}
}

func (c *schemaCache) tableExists(rd StateQuerier, table string) (bool, error) {
	c.mu.Lock()
	ok := c.tables[table]
	c.mu.Unlock()
	if ok {
		return true, nil
	}
	var exists bool
	if err := rd.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name=?)`, table).Scan(&exists); err != nil {
		return false, err
	}
	if exists {
		c.mu.Lock()
		c.tables[table] = true
		c.mu.Unlock()
	}
	return exists, nil
}

func (c *schemaCache) tableHasColumn(rd StateQuerier, table, col string) (bool, error) {
	key := schemaColKey{table: table, col: col}
	c.mu.Lock()
	ok := c.cols[key]
	c.mu.Unlock()
	if ok {
		return true, nil
	}
	var exists bool
	if err := rd.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('`+table+`') WHERE name = ?)`, col).Scan(&exists); err != nil {
		return false, err
	}
	if exists {
		c.mu.Lock()
		c.cols[key] = true
		c.mu.Unlock()
	}
	return exists, nil
}

type schemaCacheProvider interface {
	schemaCache() *schemaCache
}

type schemaCachedQuerier struct {
	StateQuerier
	cache *schemaCache
}

func (q schemaCachedQuerier) schemaCache() *schemaCache { return q.cache }
func (q schemaCachedQuerier) unwrap() StateQuerier      { return q.StateQuerier }
func (q schemaCachedQuerier) ReadOnce(key any, load func() (any, error)) (any, error) {
	return readOnce(q.StateQuerier, key, load)
}

func withSchemaCache(rd StateQuerier, cache *evalCache) StateQuerier {
	if cache == nil || cache.schema == nil {
		return rd
	}
	if _, ok := rd.(schemaCacheProvider); ok {
		return rd
	}
	return schemaCachedQuerier{StateQuerier: rd, cache: cache.schema}
}
