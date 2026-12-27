package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"strings"
	"sync/atomic"

	"modernc.org/sqlite"
)

var (
	sqlQueriesIssued atomic.Int64
	sqlRowsRead      atomic.Int64
)

// SQLQueriesIssued answers how many SQL queries this process has issued through store
// connections. It is observation, for tests that hold a face to a query budget that
// does not grow with finished history.
func SQLQueriesIssued() int64 { return sqlQueriesIssued.Load() }

// SQLRowsRead answers how many SQL result rows this process has read from store
// connections across all tables. It is observation, for tests that hold a face to a
// row-read budget that does not grow with finished history.
func SQLRowsRead() int64 { return sqlRowsRead.Load() }

// EventRowsRead answers how many event rows this process has read from SQLite.
func EventRowsRead() int64 { return eventRowsRead.Load() }

// openSQLite opens a pooled handle on dsn. fence is the read fence its connections wait at
// (read_fence.go); nil for a connection the checkpoint owner itself uses, which never waits.
func openSQLite(dsn string, fence *readFence) (*sql.DB, error) {
	return openSQLiteConn(dsn, fence, false)
}

// openStampSQLite opens a pooled read handle's data-version stamp connection: its queries
// wait at the fence like any read, but an observing cycle does not count them as reads
// started, since the read transaction each one precedes is counted.
func openStampSQLite(dsn string, fence *readFence) (*sql.DB, error) {
	return openSQLiteConn(dsn, fence, true)
}

func openSQLiteConn(dsn string, fence *readFence, stamp bool) (*sql.DB, error) {
	base, err := sqlite.NewConnector(dsn)
	if err != nil {
		return nil, err
	}
	readOnly := strings.Contains(dsn, "mode=ro")
	return sql.OpenDB(countingConnector{Connector: base, fence: fence, stamp: stamp, readOnly: readOnly}), nil
}

type countingConnector struct {
	driver.Connector
	fence    *readFence
	stamp    bool
	readOnly bool // the connection string carries mode=ro
}

// Connect holds the connection's setup at the fence: the driver runs the DSN's pragmas there,
// and the first statement on a fresh connection loads the schema inside a read transaction.
func (c countingConnector) Connect(ctx context.Context) (driver.Conn, error) {
	release := func() {}
	if c.fence != nil {
		var err error
		if release, err = c.fence.acquire(ctx, "connect", false); err != nil {
			return nil, err
		}
	}
	defer release()
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &countingConn{Conn: conn, fence: c.fence, stamp: c.stamp, readOnly: c.readOnly}, nil
}

// countingConn counts queries and, with a fence, holds each top-level read at it. A
// connection serves one goroutine at a time, so its transaction state needs no lock.
type countingConn struct {
	driver.Conn
	fence    *readFence
	stamp    bool   // a data-version stamp connection (openStampSQLite)
	readOnly bool   // opened with mode=ro: every top-level statement is a read
	inTx     bool   // a transaction is open: its statements ride its lease (or its write)
	lease    func() // the open read transaction's fence lease, nil when none
	stmts    map[string]driver.Stmt
	closed   bool
}

func (c *countingConn) endTx() {
	c.inTx = false
	if c.lease != nil {
		c.lease()
		c.lease = nil
	}
}

// admit holds a top-level read of kind ("read_tx" or "query") at the fence and answers the
// function that ends its lease; a statement inside a transaction, or on a connection with no
// fence, passes at once.
func (c *countingConn) admit(ctx context.Context, kind string) (func(), error) {
	if c.fence == nil || c.inTx {
		return func() {}, nil
	}
	return c.fence.acquire(ctx, kind, !c.stamp)
}

// admitSetup holds a statement's setup (a ping, a prepare) at the fence without counting a
// read started: the schema load it may run is a read, but the query it precedes is counted.
func (c *countingConn) admitSetup(ctx context.Context, kind string) (func(), error) {
	if c.fence == nil || c.inTx {
		return func() {}, nil
	}
	return c.fence.acquire(ctx, kind, false)
}

// isBegin says whether query opens a transaction by hand, which holds no read of its own.
func isBegin(query string) bool {
	q := strings.TrimSpace(query)
	return len(q) >= 5 && strings.EqualFold(q[:5], "BEGIN")
}

// isSingleCacheableStmt reports whether query is a single DML/DQL statement safe to
// cache on this connection.
func isSingleCacheableStmt(query string) bool {
	q := strings.TrimSpace(query)
	if q == "" {
		return false
	}
	// Multi-statement strings (e.g. migrations) cannot use a single prepared statement.
	if strings.Contains(strings.TrimRight(q, "; \t\n\r"), ";") {
		return false
	}
	// Only cache SELECT/WITH/INSERT/UPDATE/DELETE/REPLACE.
	switch q[0] {
	case 'S', 's':
		return len(q) >= 6 && strings.EqualFold(q[:6], "SELECT")
	case 'W', 'w':
		return len(q) >= 4 && strings.EqualFold(q[:4], "WITH")
	case 'I', 'i':
		return len(q) >= 6 && strings.EqualFold(q[:6], "INSERT")
	case 'U', 'u':
		return len(q) >= 6 && strings.EqualFold(q[:6], "UPDATE")
	case 'D', 'd':
		return len(q) >= 6 && strings.EqualFold(q[:6], "DELETE")
	case 'R', 'r':
		return len(q) >= 7 && strings.EqualFold(q[:7], "REPLACE")
	default:
		return false
	}
}

func (c *countingConn) takeStmt(ctx context.Context, query string) (driver.Stmt, error) {
	if c.stmts != nil {
		if stmt, ok := c.stmts[query]; ok {
			delete(c.stmts, query)
			return stmt, nil
		}
	}
	if !isBegin(query) {
		release, err := c.admitSetup(ctx, "prepare")
		if err != nil {
			return nil, err
		}
		defer release()
	}
	if p, ok := c.Conn.(driver.ConnPrepareContext); ok {
		return p.PrepareContext(ctx, query)
	}
	return c.Conn.Prepare(query)
}

func (c *countingConn) putStmt(query string, stmt driver.Stmt) {
	if c.closed || stmt == nil {
		if stmt != nil {
			_ = stmt.Close()
		}
		return
	}
	if c.stmts == nil {
		c.stmts = make(map[string]driver.Stmt, 32)
	}
	if len(c.stmts) >= 512 {
		_ = stmt.Close()
		return
	}
	if _, exists := c.stmts[query]; exists {
		_ = stmt.Close()
		return
	}
	c.stmts[query] = stmt
}

func (c *countingConn) Close() error {
	c.closed = true
	for _, stmt := range c.stmts {
		_ = stmt.Close()
	}
	c.stmts = nil
	c.endTx()
	return c.Conn.Close()
}

func (c *countingConn) Prepare(query string) (driver.Stmt, error) {
	if isSingleCacheableStmt(query) {
		stmt, err := c.takeStmt(context.Background(), query)
		if err != nil {
			return nil, err
		}
		return countingStmt{Stmt: stmt, conn: c, query: query}, nil
	}
	if !isBegin(query) {
		release, err := c.admitSetup(context.Background(), "prepare")
		if err != nil {
			return nil, err
		}
		defer release()
	}
	stmt, err := c.Conn.Prepare(query)
	if err != nil {
		return nil, err
	}
	return countingStmt{Stmt: stmt, conn: c}, nil
}

func (c *countingConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	if isSingleCacheableStmt(query) {
		stmt, err := c.takeStmt(ctx, query)
		if err != nil {
			return nil, err
		}
		return countingStmt{Stmt: stmt, conn: c, query: query}, nil
	}
	if p, ok := c.Conn.(driver.ConnPrepareContext); ok {
		if !isBegin(query) {
			release, err := c.admitSetup(ctx, "prepare")
			if err != nil {
				return nil, err
			}
			defer release()
		}
		stmt, err := p.PrepareContext(ctx, query)
		if err != nil {
			return nil, err
		}
		return countingStmt{Stmt: stmt, conn: c}, nil
	}
	return c.Prepare(query)
}

func (c *countingConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if isSingleCacheableStmt(query) {
		stmt, err := c.takeStmt(ctx, query)
		if err != nil {
			return nil, err
		}
		if se, ok := stmt.(driver.StmtExecContext); ok {
			var release func()
			if c.readOnly {
				release, err = c.admit(ctx, "query")
				if err != nil {
					c.putStmt(query, stmt)
					return nil, err
				}
			}
			res, err := se.ExecContext(ctx, args)
			if err == nil {
				recordQueryPressure(query, args)
			}
			if release != nil {
				release()
			}
			if err != nil {
				_ = stmt.Close()
				return nil, err
			}
			c.putStmt(query, stmt)
			return res, nil
		}
		c.putStmt(query, stmt)
	}
	if e, ok := c.Conn.(driver.ExecerContext); ok {
		if c.readOnly && !isBegin(query) {
			release, err := c.admit(ctx, "query")
			if err != nil {
				return nil, err
			}
			defer release()
		}
		res, err := e.ExecContext(ctx, query, args)
		if err == nil {
			recordQueryPressure(query, args)
			c.trackRawTx(query)
		}
		return res, err
	}
	return nil, driver.ErrSkip
}

// trackRawTx follows a transaction a caller runs as plain statements (the migration's BEGIN
// IMMEDIATE), whose own statements are then inside it.
func (c *countingConn) trackRawTx(query string) {
	q := strings.TrimSpace(query)
	switch {
	case len(q) >= 5 && strings.EqualFold(q[:5], "BEGIN"):
		c.inTx = true
	case len(q) >= 6 && strings.EqualFold(q[:6], "COMMIT"),
		len(q) >= 3 && strings.EqualFold(q[:3], "END"),
		len(q) >= 8 && strings.EqualFold(q[:8], "ROLLBACK") && !strings.Contains(strings.ToUpper(q), " TO "):
		c.inTx = false
	}
}

func (c *countingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if isSingleCacheableStmt(query) {
		stmt, err := c.takeStmt(ctx, query)
		if err != nil {
			return nil, err
		}
		if sq, ok := stmt.(driver.StmtQueryContext); ok {
			release, err := c.admit(ctx, "query")
			if err != nil {
				c.putStmt(query, stmt)
				return nil, err
			}
			rows, err := sq.QueryContext(ctx, args)
			if err != nil {
				release()
				_ = stmt.Close()
				return nil, err
			}
			sqlQueriesIssued.Add(1)
			recordQueryPressure(query, args)
			return countingRows{Rows: rows, query: query, release: release, onClose: func() { c.putStmt(query, stmt) }}, nil
		}
		c.putStmt(query, stmt)
	}
	if q, ok := c.Conn.(driver.QueryerContext); ok {
		release, err := c.admit(ctx, "query")
		if err != nil {
			return nil, err
		}
		rows, err := q.QueryContext(ctx, query, args)
		if err != nil {
			release()
			return nil, err
		}
		sqlQueriesIssued.Add(1)
		recordQueryPressure(query, args)
		return countingRows{Rows: rows, query: query, release: release}, nil
	}
	return nil, driver.ErrSkip
}

func (c *countingConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	// A write transaction never waits at the fence: a goroutine holding SQLite's write lock
	// must not wait behind a reader.
	var lease func()
	if opts.ReadOnly && c.fence != nil {
		var err error
		if lease, err = c.admit(ctx, "read_tx"); err != nil {
			return nil, err
		}
	}
	var tx driver.Tx
	var err error
	if b, ok := c.Conn.(driver.ConnBeginTx); ok {
		tx, err = b.BeginTx(ctx, opts)
	} else {
		tx, err = c.Conn.Begin()
	}
	if err != nil {
		if lease != nil {
			lease()
		}
		return nil, err
	}
	c.inTx, c.lease = true, lease
	return trackedTx{Tx: tx, conn: c}, nil
}

// trackedTx ends its connection's transaction state strictly after the driver's commit or
// rollback returns, so a lease is released only once SQLite has freed the reader slot.
type trackedTx struct {
	driver.Tx
	conn *countingConn
}

func (t trackedTx) Commit() error {
	err := t.Tx.Commit()
	t.conn.endTx()
	return err
}

func (t trackedTx) Rollback() error {
	err := t.Tx.Rollback()
	t.conn.endTx()
	return err
}

func (c *countingConn) CheckNamedValue(nv *driver.NamedValue) error {
	if nvc, ok := c.Conn.(driver.NamedValueChecker); ok {
		return nvc.CheckNamedValue(nv)
	}
	return driver.ErrSkip
}

func (c *countingConn) Ping(ctx context.Context) error {
	if p, ok := c.Conn.(driver.Pinger); ok {
		release, err := c.admitSetup(ctx, "ping")
		if err != nil {
			return err
		}
		defer release()
		return p.Ping(ctx)
	}
	return nil
}

func (c *countingConn) ResetSession(ctx context.Context) error {
	c.endTx()
	if s, ok := c.Conn.(driver.SessionResetter); ok {
		return s.ResetSession(ctx)
	}
	return nil
}

func (c *countingConn) IsValid() bool {
	if v, ok := c.Conn.(driver.Validator); ok {
		return v.IsValid()
	}
	return true
}

type countingStmt struct {
	driver.Stmt
	conn  *countingConn
	query string
}

func (s countingStmt) Close() error {
	if s.query != "" {
		s.conn.putStmt(s.query, s.Stmt)
		return nil
	}
	return s.Stmt.Close()
}

func (s countingStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	if e, ok := s.Stmt.(driver.StmtExecContext); ok {
		if s.conn.readOnly {
			release, err := s.conn.admit(ctx, "query")
			if err != nil {
				return nil, err
			}
			defer release()
		}
		res, err := e.ExecContext(ctx, args)
		if err == nil {
			recordQueryPressure(s.query, args)
		}
		return res, err
	}
	return nil, driver.ErrSkip
}

func (s countingStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	if q, ok := s.Stmt.(driver.StmtQueryContext); ok {
		release, err := s.conn.admit(ctx, "query")
		if err != nil {
			return nil, err
		}
		rows, err := q.QueryContext(ctx, args)
		if err != nil {
			release()
			return nil, err
		}
		sqlQueriesIssued.Add(1)
		recordQueryPressure(s.query, args)
		return countingRows{Rows: rows, query: s.query, release: release}, nil
	}
	return nil, driver.ErrSkip
}

func (s countingStmt) Query(args []driver.Value) (driver.Rows, error) {
	release, err := s.conn.admit(context.Background(), "query")
	if err != nil {
		return nil, err
	}
	rows, err := s.Stmt.Query(args)
	if err != nil {
		release()
		return nil, err
	}
	sqlQueriesIssued.Add(1)
	named := make([]driver.NamedValue, len(args))
	for i, value := range args {
		named[i] = driver.NamedValue{Ordinal: i + 1, Value: value}
	}
	recordQueryPressure(s.query, named)
	return countingRows{Rows: rows, query: s.query, release: release}, nil
}

func (s countingStmt) CheckNamedValue(nv *driver.NamedValue) error {
	if nvc, ok := s.Stmt.(driver.NamedValueChecker); ok {
		return nvc.CheckNamedValue(nv)
	}
	return driver.ErrSkip
}

type countingRows struct {
	driver.Rows
	query   string
	release func() // ends the query's fence lease; nil for none
	onClose func() // returns cached statement to conn; nil for none
}

// Close ends the lease strictly after the driver's rows close, which frees the statement's
// hold on its snapshot.
func (r countingRows) Close() error {
	err := r.Rows.Close()
	if r.onClose != nil {
		r.onClose()
	}
	if r.release != nil {
		r.release()
	}
	return err
}

func (r countingRows) Next(dest []driver.Value) error {
	err := r.Rows.Next(dest)
	if err == nil {
		sqlRowsRead.Add(1)
		recordQueryPressureRow(r.query)
	}
	return err
}
