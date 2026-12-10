package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

// The exit-code contract of every tillr watch face, in both --store and --state
// modes, is the record package's: 0 success (or wait emitted notices); 1 a negative
// decision (quiet wait --timeout, lint findings); 2 usage; 3 incompatible schema, a
// store failure, or a running build older than the installed one that stopped wait; 4
// an external dependency (unreadable rules or paths, SQLite or file I/O, git); 5 a bug. An error carries its code as an
// exitError, or is classified by errors.Is/As against typed errors — never by its text.

// exitError is an error whose exit code was fixed where it was made.
type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string { return e.err.Error() }
func (e *exitError) Unwrap() error { return e.err }

// withExit tags err with code unless it already carries one.
func withExit(code int, err error) error {
	if err == nil {
		return nil
	}
	var ee *exitError
	if errors.As(err, &ee) {
		return err
	}
	return &exitError{code: code, err: err}
}

// usagef builds a usage error (exit 2).
func usagef(format string, args ...any) error {
	return &exitError{code: record.ExitUsage, err: fmt.Errorf(format, args...)}
}

// asUsage tags err as a usage error.
func asUsage(err error) error { return withExit(record.ExitUsage, err) }

// asExternal tags err as an external-dependency error (exit 4).
func asExternal(err error) error { return withExit(record.ExitExternal, err) }

// incompatibleSchemaError is a backend whose recorded schema version this program
// does not read.
type incompatibleSchemaError struct {
	path        string
	found, want int64
}

func (e *incompatibleSchemaError) Error() string {
	return fmt.Sprintf("%s records schema version %d; this watcher reads schema version %d", e.path, e.found, e.want)
}

// backend names the database a command was pointed at, for classifying a failure.
type backend struct {
	path  string
	state bool
}

// scanBackend finds the --store or --state value in args without parsing the rest.
func scanBackend(args []string) backend {
	var b backend
	for i, a := range args {
		name, val, hasVal := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if !strings.HasPrefix(a, "-") || (name != "store" && name != "state") {
			continue
		}
		if !hasVal {
			if i+1 >= len(args) {
				continue
			}
			val = args[i+1]
		}
		if val == "" {
			continue
		}
		b = backend{path: val, state: name == "state"}
	}
	return b
}

// probeSchema reads the backend's recorded schema version without migrating or
// creating anything and answers an incompatibleSchemaError when it is not the one
// this program reads. Any probe failure answers nil: the probe only upgrades a
// failure to an incompatibility when it can read the version.
func probeSchema(b backend) error {
	if b.path == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	probePath := b.path
	if abs, err := filepath.Abs(probePath); err == nil {
		probePath = abs
	}
	u := url.URL{Scheme: "file", OmitHost: true, Path: filepath.ToSlash(probePath), RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil
	}
	defer db.Close()
	if b.state {
		var raw string
		if db.QueryRowContext(ctx, `SELECT value FROM watch_meta WHERE key = 'schema_version'`).Scan(&raw) != nil {
			return nil
		}
		found, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || found == watch.SQLiteStateSchemaVersion {
			return nil
		}
		return &incompatibleSchemaError{path: b.path, found: found, want: watch.SQLiteStateSchemaVersion}
	}
	var found int64
	if db.QueryRowContext(ctx, `SELECT COALESCE(MAX(version),0) FROM schema_migrations`).Scan(&found) != nil {
		return nil
	}
	if found > store.SchemaVersion {
		return &incompatibleSchemaError{path: b.path, found: found, want: store.SchemaVersion}
	}
	return nil
}

// exitFor classifies err into the exit code and, when the failure came from the
// backend, tags an incompatible schema as such.
func exitFor(err error, b backend) int {
	var ee *exitError
	switch {
	case err == nil:
		return record.ExitOK
	case errors.As(err, &ee):
		return ee.code
	case errors.Is(err, watch.ErrInvestigationRequired),
		errors.Is(err, watch.ErrInvalidSilenceBinding),
		errors.Is(err, watch.ErrInvalidTriageOutcome),
		errors.Is(err, watch.ErrTriageNotEligible),
		errors.Is(err, watch.ErrTriageAlreadyClaimed),
		errors.Is(err, watch.ErrAlertNotFound),
		errors.Is(err, watch.ErrRootRequired):
		return record.ExitUsage
	case store.IsBusy(err):
		return record.ExitIncompatible
	}
	var inc *incompatibleSchemaError
	if errors.As(err, &inc) || probeSchema(b) != nil {
		return record.ExitIncompatible
	}
	return record.ExitExternal
}

// failer answers a function that prints err and returns its exit code.
func failer(stderr io.Writer, b backend) func(error) int {
	return func(err error) int {
		fmt.Fprintln(stderr, "tillr watch:", err)
		return exitFor(err, b)
	}
}

// applyFailure tags a refusal from applying a command to the backend as a usage
// error: the arguments named something the backend refuses. A busy store is a
// store failure, so it keeps its own classification.
func applyFailure(err error) error {
	if err == nil || store.IsBusy(err) {
		return err
	}
	return asUsage(err)
}

// ruleLoadFailure classifies a failure to load rules: an unreadable rules path is an
// external failure, a rule the loader refuses is a malformed input record.
func ruleLoadFailure(err error) error {
	var pathErr *fs.PathError
	if err == nil || errors.As(err, &pathErr) || errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
		return asExternal(err)
	}
	return asUsage(err)
}

// seenFailure tags a refused seen cursor as a usage error.
func seenFailure(err error) error { return applyFailure(err) }
