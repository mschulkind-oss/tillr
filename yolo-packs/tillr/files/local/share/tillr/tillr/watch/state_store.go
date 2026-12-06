package watch

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// watchEventKinds is every event kind the watcher appends. The tillr store
// registers them to the watch owner, and its notice log is these kinds.
var watchEventKinds = []string{openedKind, resolvedKind, acknowledgedKind, trackedKind, silencedKind, reopenedKind, investigatedKind, settledKind, itemLinkedKind, silenceLiftedKind, ruleSetKind, ruleResetKind, triageStartedKind, triagedKind, escalatedKind}

// StoreState adapts a tillr store to WatchState with today's tables and
// events unchanged: episodes and overrides in .tillr/state.db, notices in the
// store's events table and cursors in foreground_delivery.
type StoreState struct {
	Store *store.Store
}

var _ WatchState = StoreState{}

// Tables names the store's event log and its foreground_delivery cursors.
func (s StoreState) Tables() StateTables {
	return StateTables{Events: "events", Delivery: "foreground_delivery"}
}

// ItemRefsMustExist is true: an --item reference names a store item.
func (s StoreState) ItemRefsMustExist() bool { return true }

// ReadState runs fn on one store read transaction.
func (s StoreState) ReadState(ctx context.Context, fn func(StateReader) error) error {
	if s.Store == nil {
		return fmt.Errorf("watch: StoreState has no store")
	}
	return s.Store.ReadTx(ctx, func(rd *store.Reader) error {
		return fn(storeStateReader{rd})
	})
}

// WriteState runs fn in one store write transaction.
func (s StoreState) WriteState(ctx context.Context, fn func(StateWriter) error) error {
	if s.Store == nil {
		return fmt.Errorf("watch: StoreState has no store")
	}
	return s.Store.WriteTx(ctx, func(tx *store.Tx) error {
		return fn(storeStateWriter{storeStateReader{tx.Reader()}, tx})
	})
}

// Close does nothing: the caller that opened the store closes it.
func (s StoreState) Close() error { return nil }

type storeStateReader struct{ *store.Reader }

func (r storeStateReader) NoticesSince(since int64, kinds ...string) ([]StateEvent, error) {
	if len(kinds) == 0 {
		kinds = watchEventKinds
	}
	evs, err := r.EventsOfKind(since, kinds...)
	if err != nil {
		return nil, err
	}
	out := make([]StateEvent, 0, len(evs))
	for _, ev := range evs {
		se := StateEvent{Seq: ev.Seq, Kind: ev.Kind, ObjectType: ev.ObjectType, Payload: ev.Payload, At: ev.At}
		if ev.ObjectID != nil {
			se.ObjectID = *ev.ObjectID
		}
		out = append(out, se)
	}
	return out, nil
}

type storeStateWriter struct {
	storeStateReader
	tx *store.Tx
}

func (w storeStateWriter) Exec(query string, args ...any) (sql.Result, error) {
	return w.tx.Exec(query, args...)
}

func (w storeStateWriter) Query(query string, args ...any) (*sql.Rows, error) {
	return w.tx.Query(query, args...)
}

func (w storeStateWriter) QueryRow(query string, args ...any) *sql.Row {
	return w.tx.QueryRow(query, args...)
}

func (w storeStateWriter) AppendNotice(e StateEvent) (int64, error) {
	ev := event.Event{Kind: e.Kind, ObjectType: e.ObjectType, Payload: e.Payload, At: e.At}
	if ev.At.IsZero() {
		ev.At = time.Now()
	}
	if e.ObjectID != "" {
		id := e.ObjectID
		ev.ObjectID = &id
	}
	return w.tx.Append(ev)
}

// storeWriter adapts a store write transaction to StateWriter, so a change
// planned against either backend applies inside store.ApplyPlan.
func storeWriter(tx *store.Tx) StateWriter {
	return storeStateWriter{storeStateReader{tx.Reader()}, tx}
}

// storeReaderOf answers the tillr store reader behind q, or nil when q reads
// a standalone state file.
func storeReaderOf(q StateQuerier) *store.Reader {
	if u, ok := q.(interface{ unwrap() StateQuerier }); ok {
		q = u.unwrap()
	}
	switch v := q.(type) {
	case *store.Reader:
		return v
	case storeStateReader:
		return v.Reader
	case storeStateWriter:
		return v.Reader
	}
	return nil
}

// storeTxOf answers the tillr store transaction behind w, or nil when w
// writes a standalone state file.
func storeTxOf(w StateWriter) *store.Tx {
	if sw, ok := w.(storeStateWriter); ok {
		return sw.tx
	}
	return nil
}
