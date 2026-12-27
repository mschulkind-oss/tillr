package store

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/tlog"
)

const slowStoreOperation = 50 * time.Millisecond

// sqlShape deliberately keeps only the statement verb. SQL text can contain inline
// literals, so it must never become a log attribute.
func sqlShape(query string) string {
	fields := strings.Fields(strings.TrimSpace(query))
	if len(fields) == 0 {
		return "SQL"
	}
	verb := strings.ToUpper(strings.Trim(fields[0], "(;"))
	switch verb {
	case "SELECT", "INSERT", "UPDATE", "DELETE", "REPLACE", "PRAGMA", "WITH", "BEGIN", "COMMIT", "ROLLBACK", "VACUUM", "CREATE", "ALTER", "DROP":
		return verb
	default:
		return "SQL"
	}
}

func storeOutcome(err error) string {
	switch {
	case err == nil:
		return "ok"
	case IsBusy(err):
		return "busy"
	default:
		return "error"
	}
}

func logStoreOperation(ctx context.Context, module tlog.Module, op, shape string, started time.Time, err error, attrs ...tlog.Attr) {
	dur := time.Since(started)
	base := make([]tlog.Attr, 0, 5+len(attrs))
	base = append(base, tlog.Str("op", op), tlog.Str("outcome", storeOutcome(err)), tlog.DurMS("dur_ms", dur))
	if shape != "" {
		base = append(base, tlog.Str("sql_shape", shape))
	}
	base = append(base, attrs...)
	module.Trace(ctx, op+".completed", base...)
	if err != nil {
		module.Warn(ctx, op+".failed", append(base, tlog.ErrKind("err", err))...)
		return
	}
	if dur >= slowStoreOperation {
		module.Debug(ctx, op+".slow", base...)
	}
}

func logCheckpoint(ctx context.Context, started time.Time, err error, attrs ...tlog.Attr) {
	logStoreOperation(ctx, tlog.StoreWAL, "checkpoint", "", started, err, attrs...)
	if err != nil {
		return
	}
	base := []tlog.Attr{tlog.Str("op", "checkpoint"), tlog.Str("outcome", storeOutcome(err)), tlog.DurMS("dur_ms", time.Since(started))}
	base = append(base, attrs...)
	tlog.StoreWAL.Debug(ctx, "checkpoint.completed", base...)
}

type loggedQueryer struct {
	q queryer
}

func logQueryer(_ context.Context, q queryer) queryer {
	return loggedQueryer{q: q}
}

func (q loggedQueryer) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	started := time.Now()
	rows, err := q.q.QueryContext(ctx, query, args...)
	logStoreOperation(ctx, tlog.Store, "query", sqlShape(query), started, err)
	return rows, err
}

func (q loggedQueryer) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	started := time.Now()
	row := q.q.QueryRowContext(ctx, query, args...)
	logStoreOperation(ctx, tlog.Store, "query-row", sqlShape(query), started, row.Err())
	return row
}
