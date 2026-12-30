package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"runtime"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/tlog"
)

const (
	writeRetryMaxAttempts = 5
	writeRetryInitialWait = 25 * time.Millisecond
	writeRetryMaxWait     = 500 * time.Millisecond
)

// isRetryableWriteErr answers whether err is a transient SQLite lock contention error
// worth retrying on write transaction begin or commit: SQLITE_BUSY (5), SQLITE_LOCKED (6),
// or SQLITE_PROTOCOL (15), with any extended code.
func isRetryableWriteErr(err error) bool {
	if IsBusy(err) {
		return true
	}
	var e interface{ Code() int }
	if !errors.As(err, &e) {
		return false
	}
	return (e.Code() & 0xff) == 6
}

func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Tx is one write transaction: the state change and the event describing it commit
// together, so a reader never sees one without the other (design §5.1). It is the
// counterpart of Reader — a utility writes and reads its own rows through these two
// and never opens the database itself.
type Tx struct {
	ctx             context.Context
	tx              *sql.Tx
	storePath       string
	events          *eventCache
	notify          txNotifyState
	atCurrentSchema bool
}

type writeObserverKey struct{}

// ObserveWrites observes each WriteTx made with this context, including time
// spent waiting for admission. The observer is called after releasing the writer
// and must be safe for concurrent calls when the context is shared.
func ObserveWrites(ctx context.Context, observe func(start, end time.Time)) context.Context {
	return context.WithValue(ctx, writeObserverKey{}, observe)
}

// WriteTx runs fn inside one write transaction and commits it. An error from fn rolls
// the whole transaction back, so a refused transition leaves no row and no event: the
// two are one transaction, not two writes a caller must remember to pair.
//
// The begin takes the store's write lock: the handle's connection begins IMMEDIATE
// (dsn, open.go), so this read-then-write transaction waits for an in-flight writer
// instead of being answered SQLITE_BUSY at its first write, and a second writer waits
// here rather than failing.
func (s *Store) WriteTx(ctx context.Context, fn func(*Tx) error) error {
	if observe, ok := ctx.Value(writeObserverKey{}).(func(time.Time, time.Time)); ok {
		start := time.Now()
		defer func() { observe(start, time.Now()) }()
	}
	operation := ""
	if os.Getenv("TILLR_SQLITE_TRACE") == "1" {
		if pc, _, _, ok := runtime.Caller(1); ok {
			operation = runtime.FuncForPC(pc).Name()
		}
	}
	var nstate txNotifyState
	if err := s.writeTx(ctx, operation, func(tx *Tx) error {
		if err := fn(tx); err != nil {
			return err
		}
		nstate = tx.notify
		return nil
	}); err != nil {
		return err
	}
	s.publishNotify(nstate)
	return nil
}

// writeTx is WriteTx with the traced operation named by the caller, so a checkpoint
// cycle's own writes read as what they are rather than as the function that called them.
// Nothing about checkpoints is decided here: the handle's commits never checkpoint (dsn).
func (s *Store) writeTx(ctx context.Context, operation string, fn func(*Tx) error) (result error) {
	trace := startSQLiteTrace(s.path, operation)
	defer func() { trace.finish(result) }()
	started := time.Now()
	retries := 0
	defer func() {
		attrs := []tlog.Attr{tlog.Int("retries", retries)}
		if operation != "" {
			attrs = append(attrs, tlog.Str("operation", operation))
		}
		logStoreOperation(ctx, tlog.Store, "write", "", started, result, attrs...)
	}()
	// This process's writers take turns before asking SQLite (writequeue.go), so the
	// busy handler only ever arbitrates between processes.
	queue := writeQueueFor(s.path)
	leave, waited, err := queue.enter(ctx, s.busyTimeout)
	if err != nil {
		return fmt.Errorf("store: waiting for this process's turn to write: %w", err)
	}
	defer leave()
	if waited {
		trace.record("queue.waited", nil)
	}
	maxRetries := writeRetryMaxAttempts
	if s.busyTimeout <= 0 {
		// WithBusyTimeout(0) explicitly asks for no lock waiting.
		maxRetries = 0
	}
	delay := writeRetryInitialWait
	for attempt := 0; ; attempt++ {
		retryable, err := s.writeTxOnce(ctx, trace, queue, fn)
		if err == nil || !retryable || attempt >= maxRetries {
			return err
		}
		// Logged only after the transaction has ended, so no log lock is held inside it.
		retries++
		tlog.Store.Debug(ctx, "busy-retry", tlog.Str("category", "busy"), tlog.Int("attempt", attempt+1), tlog.ErrKind("err", err))
		trace.record("retry.busy", err)
		if err := sleepContext(ctx, delay); err != nil {
			return fmt.Errorf("store: waiting to retry busy write transaction: %w", err)
		}
		delay *= 2
		if delay > writeRetryMaxWait {
			delay = writeRetryMaxWait
		}
	}
}

func (s *Store) writeTxOnce(ctx context.Context, trace *sqliteTraceSpan, queue *writeQueue, fn func(*Tx) error) (retryable bool, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return isRetryableWriteErr(err), fmt.Errorf("store: beginning the write transaction: %w", err)
	}
	trace.record("acquired", nil)
	// The I/O guard (ioguard.go) sees this goroutine as a writer until the commit or the
	// rollback has released the lock.
	defer enterWrite()()
	// Rollback after a successful commit answers ErrTxDone, which is the state the
	// transaction is already in; the commit's own error is the one reported.
	defer tx.Rollback()
	if err := fn(&Tx{ctx: ctx, tx: tx, storePath: s.path, events: s.events, atCurrentSchema: s.atCurrentSchema}); err != nil {
		return isRetryableWriteErr(err), err
	}
	if err := tx.Commit(); err != nil {
		return isRetryableWriteErr(err), fmt.Errorf("store: committing the write transaction: %w", err)
	}
	queue.committed.Add(1)
	return false, nil
}

// Append writes one event inside this transaction, through the substrate's append
// primitive. An unregistered kind is refused, and the refusal takes the transaction's
// rows with it.
func (t *Tx) Append(e event.Event) (seq int64, err error) {
	started := time.Now()
	defer func() { logStoreOperation(t.ctx, tlog.Store, "event-append", "INSERT", started, err) }()
	seq, err = event.Append(t.ctx, t.tx, e)
	if err != nil {
		return 0, err
	}
	if hooks := appendHooks(); len(hooks) > 0 {
		if !t.atCurrentSchema {
			version, verr := schemaVersion(t.ctx, t.tx)
			if verr != nil {
				return 0, verr
			}
			if version >= SchemaVersion {
				t.atCurrentSchema = true
			}
		}
		if t.atCurrentSchema {
			for _, hook := range hooks {
				if err := hook(t, e, seq); err != nil {
					return 0, fmt.Errorf("store: projecting appended %q event: %w", e.Kind, err)
				}
			}
		}
	}
	t.notify.appended = append(t.notify.appended, appendedEvent{ev: e, seq: seq})
	return seq, nil
}

// Exec runs one statement inside this transaction.
func (t *Tx) Exec(query string, args ...any) (result sql.Result, err error) {
	started := time.Now()
	defer func() {
		attrs := []tlog.Attr{}
		if result != nil {
			if rows, rowsErr := result.RowsAffected(); rowsErr == nil {
				attrs = append(attrs, tlog.Int64("rows_affected", rows))
			}
		}
		logStoreOperation(t.ctx, tlog.Store, "exec", sqlShape(query), started, err, attrs...)
	}()
	result, err = t.tx.ExecContext(t.ctx, query, args...)
	if err != nil {
		return nil, err
	}
	t.notify.mutated = true
	return result, nil
}

// ExecNoWake runs one statement inside this transaction without marking the
// transaction as a queue change. Use it only when the rows written are observed
// through an event appended in the same transaction, or are bookkeeping no
// wake-hint subscriber schedules work from.
func (t *Tx) ExecNoWake(query string, args ...any) (result sql.Result, err error) {
	started := time.Now()
	defer func() {
		attrs := []tlog.Attr{}
		if result != nil {
			if rows, rowsErr := result.RowsAffected(); rowsErr == nil {
				attrs = append(attrs, tlog.Int64("rows_affected", rows))
			}
		}
		logStoreOperation(t.ctx, tlog.Store, "exec", sqlShape(query), started, err, attrs...)
	}()
	return t.tx.ExecContext(t.ctx, query, args...)
}

// Query runs one query inside this transaction.
func (t *Tx) Query(query string, args ...any) (*sql.Rows, error) {
	started := time.Now()
	rows, err := t.tx.QueryContext(t.ctx, query, args...)
	logStoreOperation(t.ctx, tlog.Store, "query", sqlShape(query), started, err)
	return rows, err
}

// QueryRow runs one query inside this transaction, answering at most one row.
func (t *Tx) QueryRow(query string, args ...any) *sql.Row {
	started := time.Now()
	row := t.tx.QueryRowContext(t.ctx, query, args...)
	logStoreOperation(t.ctx, tlog.Store, "query-row", sqlShape(query), started, row.Err())
	return row
}

// Reader answers a read surface over this transaction, so a write face reads the
// state it is about to change in the same transaction that changes it. A reader built
// over the store's own handle instead would not see the transaction's uncommitted
// rows, and the read and the write would describe two different moments.
func (t *Tx) Reader() *Reader {
	return &Reader{ctx: t.ctx, q: logQueryer(t.ctx, t.tx), storePath: t.storePath, events: t.events}
}
