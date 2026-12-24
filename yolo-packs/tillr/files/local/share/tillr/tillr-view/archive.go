package main

import (
	"fmt"
	"net/http"
	"strconv"
)

const (
	archiveDefaultLimit = 50
	archiveMaxLimit     = 200
)

type archiveQuery struct {
	before *int64
	limit  int
}

// parseArchiveQuery gives every historical Observatory list the same keyset contract.
// Limits above the maximum are clamped; malformed and non-positive cursors or limits are
// caller errors rather than values that can silently turn a bounded page into a scan.
func parseArchiveQuery(req *http.Request) (archiveQuery, *apiFailure) {
	q := archiveQuery{limit: archiveDefaultLimit}
	values := req.URL.Query()
	for key := range values {
		if key != "before_seq" && key != "limit" {
			continue
		}
		if len(values[key]) != 1 {
			return q, failure(codeBadQuery, "%s must appear once", key)
		}
	}
	if raw := values.Get("before_seq"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 0 {
			return q, failure(codeBadQuery, "before_seq must be a nonnegative integer")
		}
		q.before = &n
	}
	if raw := values.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			return q, failure(codeBadQuery, "limit must be a positive integer")
		}
		if n > archiveMaxLimit {
			n = archiveMaxLimit
		}
		q.limit = n
	}
	return q, nil
}

func archiveCursor(lastSeq int64, more bool) string {
	if !more || lastSeq <= 0 {
		return ""
	}
	return fmt.Sprint(lastSeq)
}
