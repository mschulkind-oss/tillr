package main

import (
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/mschulkind-oss/tillr/store"
)

// heavyProofSummary is the heavy_proof_summary row the Control Room reads: the in-flight
// proof, the last ended tip, the last fixer, and the ring of recent completed durations.
type heavyProofSummary struct {
	headSeq         int64
	inFlight        bool
	inFlightSHA     string
	inFlightStartMS int64
	lastEndedSHA    string
	fixerID         string
	durationsMS     []int64
}

// readHeavyProofSummary reads the singleton summary row in O(1). usable is false when the
// table is missing (an unmigrated store) or the row's head_seq is not the newest
// drain.heavy-progress event, so the caller falls back to the legacy read. It never writes.
func readHeavyProofSummary(r *store.Reader) (heavyProofSummary, bool, error) {
	var s heavyProofSummary
	var inFlight int
	var durations string
	err := r.QueryRow(`SELECT head_seq, in_flight, in_flight_sha, in_flight_start_ms, last_ended_sha, last_fixer_id, durations_ms
FROM heavy_proof_summary WHERE id = 1`).Scan(&s.headSeq, &inFlight, &s.inFlightSHA, &s.inFlightStartMS, &s.lastEndedSHA, &s.fixerID, &durations)
	if errors.Is(err, sql.ErrNoRows) || isMissingTable(err) {
		return s, false, nil
	}
	if err != nil {
		return s, false, err
	}
	var newest int64
	err = r.QueryRow(`SELECT COALESCE((SELECT seq FROM events WHERE kind = 'drain.heavy-progress' ORDER BY seq DESC LIMIT 1), 0)`).Scan(&newest)
	if err != nil && !isMissingTable(err) {
		return s, false, err
	}
	if s.headSeq != newest {
		return s, false, nil
	}
	if err := json.Unmarshal([]byte(durations), &s.durationsMS); err != nil {
		return s, false, err
	}
	s.inFlight = inFlight != 0
	return s, true, nil
}
