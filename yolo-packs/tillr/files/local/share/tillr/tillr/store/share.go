package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

// A process shares one set of underlying connections per canonical store path: while at
// least one handle from Open, OpenMigrated or OpenRead is open, a later open of the same
// path with the same options leases the same writable *sql.DB (and its sidecar and lock
// file) or the same read pool, and the connections close when the last lease closes. A
// handle that owns its connections alone is the checkpoint owner's (ownerConnections),
// EditExisting's (it must not switch the journal mode) and a read of a private copy.

// shareKey names what two opens must agree on to share connections.
type shareKey struct {
	path      string
	read      bool
	busy      time.Duration
	readConns int
}

// leaseToken makes closing one handle twice give its lease back once.
type leaseToken struct{ done atomic.Bool }

// sharedEntry is one live set of connections and the count of handles leasing it.
type sharedEntry struct {
	key     shareKey
	mu      sync.Mutex
	refs    int
	maxIdle int
	closed  bool
	// file is the store file's identity when the entry opened, so a store replaced at the
	// same path is never served the old connections.
	file os.FileInfo
	// proto is the first handle; every lease is a copy of it.
	proto Store
	// migrated is the schema digest this entry's connections have already migrated to.
	migrated string
}

var (
	sharedMu      sync.Mutex
	sharedEntries = map[shareKey]*sharedEntry{}

	writerMu        sync.Mutex
	writerLive      = map[string]int{}
	writerOpens     = map[string]int64{}
	secondWriterHit atomic.Int64
)

// canonicalPath names a store path the same way however it is spelled: absolute, with
// symbolic links in its directory resolved (the file itself may not exist yet).
func canonicalPath(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	dir, base := filepath.Split(abs)
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	return filepath.Join(dir, base)
}

// countWriterOpen records that a non-checkpoint writable connection pool opened for path
// and answers the key to hand back to countWriterClose. A second one opening while one is
// live is counted in SecondWriterOpens.
func countWriterOpen(path string) string {
	key := canonicalPath(path)
	writerMu.Lock()
	defer writerMu.Unlock()
	if writerLive[key] > 0 {
		secondWriterHit.Add(1)
	}
	writerLive[key]++
	writerOpens[key]++
	return key
}

func countWriterClose(key string) {
	writerMu.Lock()
	defer writerMu.Unlock()
	if writerLive[key] > 0 {
		writerLive[key]--
	}
}

// WritableOpens answers how many writable connection pools this process has opened for
// path (non-checkpoint, canonical path). It is observation, for tests that hold a loop to
// one writer.
func WritableOpens(path string) int64 {
	key := canonicalPath(path)
	writerMu.Lock()
	defer writerMu.Unlock()
	return writerOpens[key]
}

// SecondWriterOpens answers how many times a non-checkpoint writable pool opened on a
// path while another was live in this process. Sharing makes it zero; a test fails on any.
func SecondWriterOpens() int64 { return secondWriterHit.Load() }

// Lease holds the shared connections for path open until its release is called, so that
// handles opened and closed while it is held reuse one writable pool and never reopen it.
func Lease(ctx context.Context, path string, options ...OpenOption) (release func() error, err error) {
	s, err := Open(ctx, path, true, options...)
	if err != nil {
		return nil, err
	}
	return s.Close, nil
}

// leaseEntry finds or creates the entry for key and answers it locked and open for use.
func leaseEntry(key shareKey) *sharedEntry {
	for {
		sharedMu.Lock()
		e := sharedEntries[key]
		if e == nil {
			e = &sharedEntry{key: key}
			sharedEntries[key] = e
		}
		sharedMu.Unlock()
		e.mu.Lock()
		if !e.closed {
			return e
		}
		e.mu.Unlock()
	}
}

// dropEntry removes a closed entry from the map; the caller holds e.mu.
func dropEntry(e *sharedEntry) {
	e.closed = true
	sharedMu.Lock()
	if sharedEntries[e.key] == e {
		delete(sharedEntries, e.key)
	}
	sharedMu.Unlock()
}

// lease hands out a handle on the entry's connections.
func (e *sharedEntry) lease() *Store {
	e.refs++
	e.sizePool()
	s := e.proto
	s.shared = e
	s.token = &leaseToken{}
	if e.refs > 1 && s.writable && s.lock != nil {
		// The owner lock is a flock, held per open file: each handle needs its own, or a
		// second close would share the first's cycle lock instead of meeting it.
		s.lock, _ = openOwnerLock(s.path)
	}
	if s.writable {
		if e.proto.stampDB == nil {
			e.proto.stampDB = leaseStamp(context.Background(), &e.proto)
		}
		s.stampDB = e.proto.stampDB
	}
	return &s
}

// leaseStamp opens a writable lease's own read-only connection for PRAGMA data_version,
// which changes only when another connection commits: leases share one writer pool, so
// without a connection of its own a lease would never see a commit another lease made on
// the same pooled connection. Nil when it cannot be opened, as a one-connection handle.
func leaseStamp(ctx context.Context, s *Store) *sql.DB {
	db, err := openStampSQLite(dsn(s.path, true, s.busyTimeout), s.fence)
	if err != nil {
		return nil
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil
	}
	return db
}

func openSharedWritable(ctx context.Context, path string, create, migrate bool, cfg openConfig) (*Store, error) {
	info, err := os.Stat(path)
	if err != nil && !create {
		return openWritable(ctx, path, migrate, cfg)
	}
	e := leaseEntry(shareKey{path: canonicalPath(path), busy: cfg.busyTimeout})
	defer e.mu.Unlock()
	if e.refs > 0 {
		// A schema registered since the entry migrated may need SQL functions that its
		// open connections predate; such an open owns its connections.
		changed := migrate && e.migrated != "" && e.migrated != schemaDigest()
		if !changed && info != nil && e.file != nil && os.SameFile(info, e.file) {
			s := e.lease()
			if migrate {
				if err := e.migrateLease(ctx, s, cfg.guardActiveOwner); err != nil {
					e.refs--
					return nil, err
				}
			}
			return s, nil
		}
		// The store at this path is not the one the entry holds.
		return openWritable(ctx, path, migrate, cfg)
	}
	s, err := openWritable(ctx, path, migrate, cfg)
	if err != nil {
		dropEntry(e)
		return nil, err
	}
	e.file, _ = os.Stat(path)
	e.proto = *s
	if migrate {
		e.migrated = schemaDigest()
	}
	e.proto.writerKey = s.writerKey
	return e.lease(), nil
}

// migrateLease migrates the entry's store if this program's schema is not applied yet;
// the entry's first migration is the only one unless a registration changes the schema.
func (e *sharedEntry) migrateLease(ctx context.Context, s *Store, guardActiveOwner bool) error {
	digest := schemaDigest()
	if e.migrated == digest {
		s.atCurrentSchema = true
		return nil
	}
	trace := startSQLiteTrace(s.path, "open")
	err := s.ensureMigrated(ctx, guardActiveOwner, trace)
	trace.finish(err)
	if err == nil {
		e.migrated = digest
		e.proto.atCurrentSchema = true
	}
	return err
}

func openSharedRead(ctx context.Context, path string, cfg openConfig) (*Store, error) {
	info, err := os.Stat(path)
	if err != nil {
		return openReadFresh(ctx, path, "", cfg)
	}
	e := leaseEntry(shareKey{path: canonicalPath(path), read: true, busy: cfg.busyTimeout, readConns: cfg.readConns})
	defer e.mu.Unlock()
	if e.refs > 0 {
		if e.file != nil && os.SameFile(info, e.file) {
			return e.lease(), nil
		}
		return openReadFresh(ctx, path, "", cfg)
	}
	s, err := openReadFresh(ctx, path, "", cfg)
	if err != nil {
		dropEntry(e)
		return nil, err
	}
	e.file = info
	e.proto = *s
	return e.lease(), nil
}

// sizePool gives a shared pool the connections each of its leases would have had
// alone, so a transaction held open by one handle never queues another handle's work, as
// when each handle owned its own connections.
func (e *sharedEntry) sizePool() {
	if e.proto.db == nil || e.refs == 0 {
		return
	}
	per := 1
	if e.key.read {
		per = e.key.readConns
	}
	n := per * e.refs
	e.proto.db.SetMaxOpenConns(n)
	if e.proto.sidecar != nil {
		e.proto.sidecar.SetMaxOpenConns(e.refs)
	}
	if n > e.maxIdle {
		e.maxIdle = n
	}
	e.proto.db.SetMaxIdleConns(e.maxIdle)
	if e.proto.writable || e.key.readConns > 1 {
		e.proto.db.SetConnMaxIdleTime(pooledConnMaxIdleTime)
	}
}

// releaseLease gives one lease back; the last one closes the connections. A writable
// handle's close first decides on a log checkpoint, as when it owned its connections
// (checkpointIfDue), outside the entry's lock because that cycle may close another handle.
func (e *sharedEntry) releaseLease(s *Store) error {
	if !s.token.done.CompareAndSwap(false, true) {
		return nil
	}
	var trace *sqliteTraceSpan
	var err error
	if s.writable {
		trace = startSQLiteTrace(s.path, "close")
		err = s.checkpointIfDue(context.Background(), trace)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.refs--
	e.sizePool()
	if e.refs > 0 {
		trace.finish(err)
		if s.lock != nil {
			s.lock.Close()
		}
		return err
	}
	if s.writable {
		if e.proto.stampDB != nil {
			err = errors.Join(err, e.proto.stampDB.Close())
			e.proto.stampDB = nil
		}
		err = errors.Join(err, s.release(trace))
		trace.finish(err)
	} else {
		err = s.closeFinal()
	}
	dropEntry(e)
	return err
}
